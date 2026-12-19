package dropby

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"drop_by/internal/dropby/tools/memory"
)

type recallRequest = memory.Query

// 整理者没有成员身份。仅由宿主启动的 user_memory 场景以全档案视角查找，
// member_id 始终只筛选作者，模型参数不决定调用身份。
func dreamingRecall(ctx context.Context, member string) bool {
	return member == "" && sceneFromContext(ctx) == sceneUserMemory
}

type recallRecord struct {
	Seq                  int64              `json:"seq,omitempty"`
	Kind                 string             `json:"type"`
	ID                   string             `json:"id"`
	Version              int                `json:"version,omitempty"`
	Revision             *int               `json:"revision,omitempty"`
	Title                string             `json:"title,omitempty"`
	Author               string             `json:"author_id"`
	Room                 string             `json:"conversation_id,omitempty"`
	Date                 string             `json:"created_at"`
	Evidence             string             `json:"save_run_id,omitempty"`
	Match                string             `json:"match,omitempty"`
	Context              *UserUnderstanding `json:"user_context,omitempty"`
	WorkID               string             `json:"work_id,omitempty"`
	WorkKind             string             `json:"work_kind,omitempty"`
	Status               string             `json:"status,omitempty"`
	Phase                string             `json:"phase,omitempty"`
	Reason               string             `json:"reason,omitempty"`
	Path                 string             `json:"path,omitempty"`
	Position             *int               `json:"position,omitempty"`
	TotalChars           *int               `json:"total_chars,omitempty"`
	body, question, card string
	at                   time.Time
	Body                 string `json:"body,omitempty"`
}

// 分享权限绑定真实消息引用的那一次保存。不能因为作者分享过旧稿，就把更新稿也编入同伴的候选。
const recallShareCTE = `WITH rooms AS (SELECT id AS conversation_id FROM conversations WHERE (?3 OR id IN (SELECT conversation_id FROM participants WHERE member_id=?1)) AND (?2='' OR id=?2)),
 saves AS MATERIALIZED (SELECT t.id,t.work_id,t.member_id,json_extract(t.result,'$.artifact_id') aid,json_extract(t.result,'$.version') ver
 FROM tool_runs t WHERE t.name='save_artifact' AND t.status='succeeded' AND json_valid(t.result)),
 visible_shares AS (SELECT r.aid,r.ver,r.member_id,r.id save_run_id,m.id message_id,m.conversation_id FROM messages m JOIN rooms p ON p.conversation_id=m.conversation_id
 JOIN json_each(m.evidence) e JOIN saves r ON r.id=e.value AND r.member_id=m.author_id) `

const recallArtifactRows = recallShareCTE + ` SELECT a.id,a.version,a.member_id,coalesce(a.conversation_id,''),a.created_at,a.title,a.content,0,
 coalesce(r.id,''),coalesce(r.work_id,''),'','','',''
 FROM artifacts a LEFT JOIN saves r ON r.aid=a.id AND r.ver=a.version AND r.member_id=a.member_id
 WHERE ((?2='' AND (?3 OR a.member_id=?1)) OR a.conversation_id IN rooms OR
 EXISTS(SELECT 1 FROM visible_shares s WHERE s.aid=a.id AND s.ver=a.version AND s.member_id=a.member_id))`

var recallSources = []struct{ kind, sql string }{
	{"artifact", recallArtifactRows},
	// 后台快捷检索使用移除遗忘片段后的原话，角色聊天历史和原始 SQL 不变。
	{"message", `SELECT m.id,0,m.author_id,m.conversation_id,m.created_at,'',
    CASE WHEN ?3 THEN coalesce((SELECT body FROM user_memory_source_excerpts WHERE message_id=m.id),m.body) ELSE m.body END,m.seq,'',m.work_id,'','','','' FROM messages m
 WHERE (NOT ?3 OR NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources WHERE message_id=m.id)) AND (?3 OR m.conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?1)) AND (?2='' OR m.conversation_id=?2)`},
	{"memory", `SELECT m.id,d.revision,m.member_id,m.conversation_id,m.updated_at,'',m.body,0,'','','','','',''` + memoryFrom + ` WHERE (?3 OR m.member_id=?1) AND (?2='' OR m.conversation_id=?2)`},
	{"whiteboard", `SELECT id,version,editor_id,conversation_id,updated_at,title,content,0,'','','',status,phase,''
 FROM board_versions WHERE (?3 OR conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?1)) AND (?2='' OR conversation_id=?2)`},
	{"work", `SELECT id,0,member_id,coalesce(conversation_id,''),created_at,instruction,result,0,'',id,kind,status,'',reason
 FROM work WHERE (?3 OR (conversation_id IS NULL AND member_id=?1) OR conversation_id IN
 (SELECT conversation_id FROM participants WHERE member_id=?1)) AND (?2='' OR conversation_id=?2)`},
}

// 只对有对应字段的来源应用快捷条件。先确定范围，避免把无关内容交给本地向量模型。
func recallKind(q recallRequest, kind string) bool {
	if len(q.Types) > 0 && !slices.Contains(q.Types, kind) {
		return false
	}
	if (q.BeforeSeq > 0 || q.AfterSeq != nil) && kind != "message" {
		return false
	}
	if (q.Version > 0 || q.History) && kind != "artifact" && kind != "whiteboard" {
		return false
	}
	if (q.Status != "" || len(q.WorkKind) > 0) && kind != "work" {
		return false
	}
	if q.WorkID != "" && kind != "message" && kind != "artifact" {
		return false
	}
	return true
}

func (s *Store) recallRows(ctx context.Context, member string, q recallRequest) ([]recallRecord, error) {
	period, err := recallTimes(q.StartTime, q.EndTime)
	if err != nil {
		return nil, err
	}
	var records []recallRecord
	for _, source := range recallSources {
		if !recallKind(q, source.kind) {
			continue
		}
		// 在数据库内定位 ID，已有记录即使没有类型前缀也可以精读。
		// 浏览只需短摘录，打开 ID 后由各记录的原文读取路径完成分页和来源展开。
		// 大意和原词查找都需要完整原文；显式条件交给 SQLite，按 ID 可使用其索引。
		bodyColumn := "substr(body,1,200)"
		if source.kind == "whiteboard" && q.ID != "" || q.Path != "" || q.Structure || len(q.Ranges) > 0 || q.Pattern != "" || len(q.Keyword) > 0 || q.Query != "" || (q.ID == "" && q.Length != 0) {
			bodyColumn = "body"
		}
		// 附件不参与原文拼接。消息自带的问题、卡片可独立定位，引用链接使用与打开消息一致的展开方式。
		extra := ",'','',''"
		if source.kind == "message" && bodyColumn == "body" {
			extra = `,coalesce((SELECT question FROM message_questions WHERE message_id=candidates.id),''),coalesce((SELECT card FROM message_cards WHERE message_id=candidates.id),''),coalesce((SELECT ` + historicalCitations + ` FROM messages m WHERE m.id=candidates.id),'')`
		}
		query := "WITH candidates(id,number,author,room,stamp,title,body,seq,receipt,wid,wkind,state,phase,reason) AS (" + source.sql +
			") SELECT id,number,author,room,stamp,title," + bodyColumn + ",seq,receipt,wid,wkind,state,phase,reason,length(body)" + extra + " FROM candidates WHERE 1=1"
		args := []any{member, q.Room, dreamingRecall(ctx, member)}

		if q.ID != "" {
			query += " AND id=?"
			args = append(args, q.ID)
		}
		if q.Author != "" {
			query += " AND author=?"
			args = append(args, q.Author)
		}
		if q.Version > 0 {
			query += " AND number=?"
			args = append(args, q.Version)
		}
		if q.BeforeSeq > 0 {
			query += " AND seq<?"
			args = append(args, q.BeforeSeq)
		}
		if q.AfterSeq != nil {
			query += " AND seq>?"
			args = append(args, *q.AfterSeq)
		}
		if q.WorkID != "" {
			query += " AND wid=?"
			args = append(args, q.WorkID)
		}
		if q.Status != "" {
			query += " AND state=?"
			args = append(args, q.Status)
		}
		if len(q.WorkKind) > 0 {
			query += " AND wkind IN (SELECT value FROM json_each(?))"
			args = append(args, asJSON(q.WorkKind))
		}
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			r := recallRecord{Kind: source.kind}
			var version int
			var citations string
			if err := rows.Scan(&r.ID, &version, &r.Author, &r.Room, &r.Date, &r.Title, &r.body, &r.Seq, &r.Evidence, &r.WorkID, &r.WorkKind, &r.Status, &r.Phase, &r.Reason, &r.TotalChars, &r.question, &r.card, &citations); err != nil {
				rows.Close()
				return nil, err
			}
			if citations != "" && citations != "[]" {
				r.body = linksFromResults(citations).render(r.body)
				n := utf8.RuneCountInString(r.body)
				r.TotalChars = &n
			}
			if r.Kind == "memory" {
				r.Revision = &version
			} else if r.Kind == "artifact" || r.Kind == "whiteboard" {
				r.Version = version
			}
			records = append(records, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if recallKind(q, recallContextKind) {
		items, err := s.recallUnderstandingRows(ctx, q)
		if err != nil {
			return nil, err
		}
		records = append(records, items...)
	}
	// RFC3339Nano 会省略末尾的零，按字符串排序会把 .1Z 放到 .12Z 前面。
	// 时间筛选和混合分页都按同一真实时刻判断。
	for i := range records {
		records[i].at, _ = time.Parse(time.RFC3339Nano, records[i].Date)
	}
	records = slices.DeleteFunc(records, func(r recallRecord) bool { return !period.contains(r.at) })
	// 空查询按时间浏览。同时间保留稳定顺序，按 ID 打开总选最新可见版本。
	sort.Slice(records, func(i, j int) bool {
		a, b := records[i], records[j]
		if q.Query == "" && (q.BeforeSeq > 0 || q.AfterSeq != nil || (len(q.Types) == 1 && q.Types[0] == "message")) {
			return a.Seq > b.Seq
		}
		if q.ID != "" && a.ID == b.ID {
			return a.Version > b.Version
		}
		if !a.at.Equal(b.at) {
			return a.at.After(b.at)
		}
		if a.Seq != b.Seq {
			return a.Seq > b.Seq
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Version > b.Version
	})
	return records, nil
}

func (s *Store) recall(ctx context.Context, member string, q recallRequest) (any, error) {
	if q.BeforeSeq < 0 || (q.AfterSeq != nil && *q.AfterSeq < 0) || q.Version < 0 || (q.Revision != nil && *q.Revision < 1) {
		return nil, fmt.Errorf("读取位置或版本无效")
	}
	for _, kind := range q.Types {
		if !slices.Contains([]string{"artifact", "message", "memory", recallContextKind, "work", "whiteboard"}, kind) {
			return nil, fmt.Errorf("未知记录类型 %q", kind)
		}
	}
	q.Query = strings.TrimSpace(q.Query)
	if strings.TrimSpace(q.SQL) != "" {
		scope := q.Room != "" || q.Author != "" || len(q.Types) > 0 || q.StartTime != "" || q.EndTime != ""
		work := q.Status != "" || q.WorkID != "" || len(q.WorkKind) > 0
		page := q.BeforeSeq != 0 || q.AfterSeq != nil || q.Limit != 0 || q.Offset != 0 || q.Length > 0
		version := q.Version != 0 || q.Revision != nil || q.SourceBodies || q.History || q.IncludeHistory
		if scope || work || page || version || q.Path != "" || q.Pattern != "" || q.Structure || len(q.Ranges) > 0 || q.Query != "" || q.ID != "" || len(q.Keyword) > 0 {
			return nil, fmt.Errorf(recallSQLHint)
		}
		return s.queryRecallSQL(ctx, q.SQL)
	}
	// 记忆按出处筛选聊天。混合查询仍按原范围检索其他记录。
	if q.Room != "" && !dreamingRecall(ctx, member) && !(len(q.Types) == 1 && q.Types[0] == recallContextKind) {
		room, err := s.Conversation(q.Room)
		if err != nil {
			return nil, err
		}
		if !contains(room.MemberIDs, member) {
			if !recallKind(q, recallContextKind) {
				return nil, fmt.Errorf("你不在这个聊天中")
			}
			q.Types = []string{recallContextKind}
		}
	}
	plan, err := planRecall(q)
	if err != nil {
		return nil, err
	}
	if q.ID == "" && (q.Revision != nil || q.SourceBodies || q.History) {
		return nil, fmt.Errorf("读取版本目录、记忆修订及来源需要 id")
	}
	records, err := s.recallRows(ctx, member, q)
	if err != nil {
		return nil, err
	}
	if q.ID != "" {
		if len(records) == 0 {
			return nil, fmt.Errorf("找不到可见的记录或指定版本")
		}
		r := records[0]
		if r.Kind != "memory" && r.Kind != recallContextKind && (q.Revision != nil || q.SourceBodies) {
			return nil, fmt.Errorf("只有记忆支持修订号及来源展开")
		}
		return s.openRecall(ctx, member, r, plan)
	}
	records = plan.candidates(records)
	if q.Query != "" && len(records) > 0 {
		hits, err := s.recallModel.rank(ctx, q.Query, records)
		if err != nil {
			return nil, fmt.Errorf("本地语义查找失败（%w）。可用 keyword 找原词，或按条件浏览。", err)
		}
		// 只按本地模型给出的相似度排序，命中段落原样交付。
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
		ranked := make([]recallRecord, 0, len(hits))
		for _, h := range hits {
			r := records[h.Index]
			r.Match = previewText(h.Match, q.Length)
			ranked = append(ranked, r)
		}
		records = ranked
	}
	// 一篇多次修改的作品占一个位置，保留最匹配的那一版；显式 version 可找回其他版。
	seen := map[string]bool{}
	page := []recallRecord{}
	limit := plan.limit
	more := false
	for _, r := range records {
		key := r.Kind + "/" + r.ID
		if q.WorkID != "" && r.Kind == "artifact" {
			key += fmt.Sprint("/", r.Version)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(seen) <= q.Offset {
			continue
		}
		if len(page) == limit {
			more = true
			break
		}
		if r.Match == "" && q.Length != -1 {
			r.Match = previewText(r.body, q.Length)
		}
		if q.Length != -1 {
			r.Reason = previewText(r.Reason, q.Length)
			r.Title = previewText(r.Title, q.Length)
			if r.Context != nil {
				r.Context.Reason = previewText(r.Context.Reason, q.Length)
			}
		}
		if q.Length == -1 {
			r.Body = r.body
			if r.Match == r.Body {
				r.Match = ""
			}
		}
		page = append(page, r)
	}
	return map[string]any{"records": page, "count": len(page), "next_offset": q.Offset + len(page), "has_more": more}, nil
}
