package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

const defaultUserMemoryBatchSize = 36

// 每次只归纳一个聊天的一批新互动。系统整理一次群聊，所有人共用来源；
// 是否允许成员读某一条，由存储层依据来源处理，与本次后台工作的身份分开。
const userMemoryReviewPrompt = `你维护真人可查看、纠正和遗忘的「关于我」。user 是本人。结合上下文区分自述、转述、角色扮演、计划与事实。孤立话题、已完成的一次委托和成员猜测无需记。对某个成员的要求只说明那段关系。值得下次接起的近况、偏好或约定，独立记下当事人的叫法、做法和适用场景。
跨领域归纳时保留局部观察，用 based_on 关联。来源包括理解原话所需的上下文。按发言时间和本人纠正时间核对支持、反例及受影响的推断。需要查证时可先返回 {"read_entry_ids":["条目ID"]} 或 {"read_source_ids":["消息ID"]}。

输出 JSON {"changes":[...]}，无变化用空数组。每项用 action 和简短的 reason：
• upsert 新条目写 body、kind（stated 或 inferred）及依据。已有条目带 id，只写改动。source_ids 和 based_on 默认追加；原依据有误时用 replace_evidence:true，列出要替换的完整列表，省略的列表沿用。新条目可用 local_id 供同批引用。cues 取正文里的活动或约定名；time_scope 用原话，能确定截止时才写 RFC3339 的 valid_until。空数组清线索，空字符串清期限或时间范围，省略沿用。模糊近况保留告知时间。
• archive 将已经结束的情况留作历史，附新依据。补述旧事仍属历史；本人重新确认的现况另记。同一次事件订正截止日用 upsert。判断过宽可收窄；原判断不成立用 retire，附原因和纠正原话的 source_ids。重用旧依据时参考 prior_corrections。
• forget 只用于本批真人的遗忘要求。id 指向旧条目，source_ids 可列要遗忘的旧消息。forget_request_id 指向本次要求，forget_request_quote 只摘遗忘要求及其对象。同句的新事实可引用同一消息 ID 另建条目。`

// 此处仅打包用户理解所需的原话、作者和时间。不把成员内部活动、系统日志或
// 无关附件正文误当作真人证据；回复指向较早的一句话时，额外按引用取其原话。
type userMemoryMessage struct {
	Seq      int64    `json:"seq"`
	ID       string   `json:"id"`
	Room     string   `json:"conversation_id"`
	Author   string   `json:"author_id"`
	Name     string   `json:"author_name,omitempty"`
	At       string   `json:"created_at"`
	Text     string   `json:"body"`
	Reply    string   `json:"reply_to,omitempty"`
	Mentions []string `json:"mentions,omitempty"`
	Question string   `json:"question,omitempty"`
}

const userMemoryMessageQuery = `SELECT m.seq,m.id,m.conversation_id,m.author_id,
 coalesce(json_extract(p.data,'$.name'),''),m.created_at,m.body,m.reply_to,m.mentions,coalesce(q.question,'')
 FROM user_memory_messages m LEFT JOIN members p ON p.id=m.author_id LEFT JOIN message_questions q ON q.message_id=m.id
 WHERE m.author_id!='system' AND NOT EXISTS (SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id) AND `

func (s *Store) userMemoryMessages(ctx context.Context, clause string, args ...any) ([]userMemoryMessage, error) {
	rows, err := s.db.QueryContext(ctx, userMemoryMessageQuery+clause, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []userMemoryMessage
	for rows.Next() {
		var m userMemoryMessage
		var mentions string
		if err := rows.Scan(&m.Seq, &m.ID, &m.Room, &m.Author, &m.Name, &m.At, &m.Text, &m.Reply, &mentions, &m.Question); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(mentions), &m.Mentions); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

type userMemoryPeer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type userMemoryRoom struct {
	ID      string           `json:"id"`
	Kind    string           `json:"kind"`
	Name    string           `json:"name"`
	Members []userMemoryPeer `json:"members"`
}

// 私聊里的“你”和群里的点名均依赖真实参与关系。只读身份和聊天类型，
// 不需要把任何成员的人格、私下印象或其他聊天室内容拼进这一段对话。
func (s *Store) userMemoryRoom(ctx context.Context, id string) (userMemoryRoom, error) {
	room := userMemoryRoom{ID: id}
	rows, err := s.db.QueryContext(ctx, `SELECT c.name,c.kind,coalesce(m.id,''),coalesce(json_extract(m.data,'$.name'),'')
 FROM conversations c LEFT JOIN participants p ON p.conversation_id=c.id LEFT JOIN members m ON m.id=p.member_id
 WHERE c.id=? ORDER BY p.rowid`, id)
	if err != nil {
		return room, err
	}
	defer rows.Close()
	for rows.Next() {
		var peer userMemoryPeer
		if err := rows.Scan(&room.Name, &room.Kind, &peer.ID, &peer.Name); err != nil {
			return room, err
		}
		if peer.ID != "" {
			room.Members = append(room.Members, peer)
		}
	}
	return room, rows.Err()
}

// 极长的档案在整份详情超过模型容量时仍提供每一条的原句和观察时间。
// 模型可读取需要的完整条目，证据列表及旧修改理由不必每次重复传输。
type userMemoryEntryIndex struct {
	ID            string   `json:"id"`
	Body          string   `json:"body,omitempty"`
	Kind          string   `json:"kind"`
	At            string   `json:"observed_at,omitempty"`
	Scope         string   `json:"time_scope,omitempty"`
	BasedOn       []string `json:"based_on,omitempty"`
	ValidUntil    string   `json:"valid_until,omitempty"`
	CorrectedAt   string   `json:"corrected_at,omitempty"`
	Historical    bool     `json:"historical,omitempty"`
	ExpiredByDate bool     `json:"expired_by_date,omitempty"`
	OwnerOnly     bool     `json:"owner_only,omitempty"`
}

type userMemoryReviewInput struct {
	Room        userMemoryRoom         `json:"room"`
	AsOf        string                 `json:"as_of"`
	Entries     []UserUnderstanding    `json:"existing_understanding,omitempty"`
	Index       []userMemoryEntryIndex `json:"compact_entry_index,omitempty"`
	Before      []userMemoryMessage    `json:"earlier_context,omitempty"`
	New         []userMemoryMessage    `json:"new_messages"`
	Sources     []userMemoryMessage    `json:"source_messages,omitempty"`
	Corrections []userMemoryCorrection `json:"prior_corrections,omitempty"`
	IndexPage   *userMemoryIndexPage   `json:"index_page,omitempty"`
	PageNote    string                 `json:"page_note,omitempty"`
	SourceNote  string                 `json:"source_note,omitempty"`
	Excerpt     *memoryReadingPart     `json:"source_excerpt,omitempty"`
}

// 不依赖正文相似度。把已有理解跨领域交给整理者，原话则在需要检查时按引用读取。
// 同一批的新用户回复始终带上前文，即使两次消息之间服务重启或隔了其他聊天。
func (e *Engine) reviewUserMemory(ctx context.Context, room string) (bool, error) {
	s := e.Store
	snap, err := s.UserMemorySnapshot(ctx, room)
	if err != nil {
		return false, err
	}
	batch := e.Config.UserMemoryBatchSize
	if batch <= 0 {
		batch = defaultUserMemoryBatchSize
	}
	// 群成员相互聊天可能有数千条。只在确有真人新互动时发出整理请求，并从
	// 第一条未处理的真人消息开始，前面的同伴发言作为语境进入同一批。
	first, err := s.userMemoryMessages(ctx, `m.conversation_id=? AND m.author_id='user' AND m.seq>? ORDER BY m.seq LIMIT 1`, room, snap.Cursor)
	if err != nil || len(first) == 0 {
		return false, err
	}
	input := userMemoryReviewInput{AsOf: time.Now().Format(time.RFC3339), Entries: snap.Entries}
	input.Room, err = s.userMemoryRoom(ctx, room)
	if err != nil {
		return false, err
	}
	input.New, err = s.userMemoryMessages(ctx, `m.conversation_id=? AND m.seq>=? ORDER BY m.seq LIMIT ?`, room, first[0].Seq, batch)
	if err != nil || len(input.New) == 0 {
		return false, err
	}
	input.Before, err = s.userMemoryMessages(ctx, `m.conversation_id=? AND m.seq<? ORDER BY m.seq DESC LIMIT ?`, room, first[0].Seq, batch)
	if err != nil {
		return false, err
	}
	slices.Reverse(input.Before)

	// 大量历史积压或长消息只影响这一批的窗口。按模型真实上限缩短前文和
	// 待处理前缀，只有实际成功交付的前缀能推进游标，余下消息仍排在原位置。
	for {
		delivered, reviewErr := e.reviewUserMemoryBatch(ctx, room, snap, input)
		if !memoryCapacity(reviewErr) {
			return delivered, reviewErr
		}
		if len(input.New) > 1 || len(input.Before) > 0 {
			input.New = input.New[:(len(input.New)+1)/2]
			input.Before = input.Before[(len(input.Before)+1)/2:]
			continue
		}
		// 简表保留正文、时态及条目间的依赖，长理由和原文号按需回读。
		if len(input.Entries) > 0 && len(input.Index) == 0 {
			for _, u := range input.Entries {
				input.Index = append(input.Index, userMemoryEntryIndex{
					ID: u.ID, Body: u.Body, Kind: u.Kind, At: u.ObservedAt, Scope: u.TimeScope, ValidUntil: u.ValidUntil,
					BasedOn: u.BasedOn, CorrectedAt: u.CorrectedAt, Historical: u.Historical, ExpiredByDate: u.ExpiredByDate, OwnerOnly: u.OwnerOnly,
				})
			}
			input.Entries = nil
			continue
		}
		return false, reviewErr
	}
}

func (e *Engine) reviewUserMemoryBatch(ctx context.Context, room string, snap UserMemorySnapshot, input userMemoryReviewInput) (bool, error) {
	s := e.Store
	known := map[string]bool{}
	for _, m := range input.Before {
		known[m.ID] = true
	}
	human := map[string]string{}
	for _, m := range input.New {
		known[m.ID] = true
		if m.Author == "user" {
			human[m.ID] = m.Text
		}
	}
	var missingReplies []string
	for _, m := range input.New {
		if m.Reply != "" && !known[m.Reply] {
			missingReplies = append(missingReplies, m.Reply)
		}
	}
	if len(missingReplies) > 0 {
		var err error
		input.Sources, err = s.userMemoryMessages(ctx, `m.conversation_id=? AND m.id IN (SELECT value FROM json_each(?)) ORDER BY m.seq`, room, asJSON(missingReplies))
		if err != nil {
			return false, err
		}
		for _, m := range input.Sources {
			known[m.ID] = true
		}
	}
	// 旧条目列出的依据可以在修订里沿用，不让模型猜一个本轮完全没看到的来源号。
	entries := understandingIndex(snap.Entries)
	oldSources := map[string]bool{}
	blocked := map[string]bool{}
	for _, id := range snap.BlockedSourceIDs {
		blocked[id] = true
	}
	offerSources := func(ids []string) {
		for _, id := range ids {
			if !blocked[id] {
				oldSources[id] = true
			}
		}
	}
	for _, entry := range input.Entries {
		offerSources(entry.SourceIDs)
	}

	ctx = context.WithValue(ctx, modelSceneKey{}, sceneUserMemory)
	ctx = withUsageCall(ctx, usageCall{purpose: string(sceneUserMemory), room: room})
	// 原样送达优先。缩到单条消息和最简目录仍超限时，才由同一个整理模型分段读。
	canPage := len(input.New) == 1 && len(input.Before) == 0 && (len(input.Index) > 0 || len(snap.Entries) == 0)
	var window userMemoryReviewWindow
	for {
		var answer struct {
			Changes     *[]UserMemoryChange `json:"changes"`
			Read        []string            `json:"read_source_ids"`
			ReadEntries []string            `json:"read_entry_ids"`
			ReadIndex   *int                `json:"read_index_offset"`
			PageNote    string              `json:"page_note"`
			ReadRange   *memorySourceRange  `json:"read_source_range"`
		}
		reply, err := window.complete(ctx, e.Model, input, snap.Corrections, entries, canPage)
		if err != nil {
			return false, err
		}
		if err = parseJSON(reply.Content, &answer); err != nil {
			return false, err
		}
		for _, note := range window.corrections {
			offerSources(note.OriginalSources)
			offerSources(note.SourceIDs)
		}
		if answer.PageNote != "" {
			window.pageNote = answer.PageNote
		}
		if answer.ReadIndex != nil {
			if !window.paged || *answer.ReadIndex < 0 || *answer.ReadIndex >= len(input.Index) {
				return false, fmt.Errorf("档案目录没有这个位置 %d", *answer.ReadIndex)
			}
			window.offset = *answer.ReadIndex
		}
		if r := answer.ReadRange; r != nil {
			if !known[r.ID] && !oldSources[r.ID] {
				return false, fmt.Errorf("用户理解整理请求了档案之外的来源 %s", r.ID)
			}
			input.Excerpt, err = s.memorySourceExcerpt(ctx, *r)
			if err != nil {
				return false, err
			}
		}
		if (answer.ReadIndex != nil || answer.ReadRange != nil) && len(answer.ReadEntries)+len(answer.Read) == 0 {
			continue
		}
		if len(answer.ReadEntries) > 0 {
			sent := understandingIndex(input.Entries)
			added := false
			for _, id := range answer.ReadEntries {
				u, ok := entries[id]
				if !ok {
					return false, fmt.Errorf("用户理解整理请求了档案之外的条目 %s", id)
				}
				if _, ok := sent[id]; !ok {
					input.Entries = append(input.Entries, u)
					offerSources(u.SourceIDs)
					sent[id] = u
					added = true
				}
			}
			if !added && len(answer.Read) == 0 {
				return false, fmt.Errorf("用户理解整理重复索取已交付条目")
			}
			if len(answer.Read) == 0 {
				continue
			}
		}
		if len(answer.Read) > 0 {
			var ids []string
			for _, id := range answer.Read {
				if !oldSources[id] {
					return false, fmt.Errorf("用户理解整理请求了档案之外的来源 %s", id)
				}
				if !known[id] {
					ids = append(ids, id)
				}
			}
			if len(ids) == 0 {
				return false, fmt.Errorf("用户理解整理重复索取已交付来源")
			}
			sources, err := s.userMemoryMessages(ctx, `m.id IN (SELECT value FROM json_each(?)) ORDER BY m.seq`, asJSON(ids))
			if err != nil {
				return false, err
			}
			if len(sources) == 0 {
				return false, ErrUserMemoryConflict
			}
			input.Sources = append(input.Sources, sources...)
			for _, m := range sources {
				known[m.ID] = true
			}
			continue
		}
		if answer.Changes == nil {
			return false, fmt.Errorf("用户理解整理缺少 changes，未移动游标")
		}
		changes := *answer.Changes
		for i := range changes {
			change := &changes[i]
			for _, id := range change.SourceIDs {
				if !known[id] && !oldSources[id] && !slices.Contains(entries[change.ID].SourceIDs, id) {
					return false, fmt.Errorf("用户理解整理引用了未提供的消息 %s", id)
				}
			}
			if change.Action == "forget" {
				change.ForgetRequestQuote = strings.TrimSpace(change.ForgetRequestQuote)
				if change.ForgetRequestQuote == "" || !strings.Contains(human[change.ForgetRequestID], change.ForgetRequestQuote) {
					return false, fmt.Errorf("遗忘需要本批真人明确提出要求的原话")
				}
			}
		}
		through := input.New[len(input.New)-1].Seq
		if err := s.ApplyUserMemory(ctx, room, snap, through, changes); err != nil {
			return false, err
		}
		if len(changes) > 0 {
			e.Hub.Publish("")
		}
		return true, nil
	}
}

// 模型请求在调度间隔之后才开始，串行消费；空库和只含成员对话的库不会发请求。
// 失败只延后这个聊天，其他聊天继续。已确认的整理与游标由 Store 一起提交。
func (e *Engine) runUserMemory(ctx context.Context) {
	interval := e.Config.UserMemoryInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := e.dispatchUserMemory(ctx, interval); err != nil && ctx.Err() == nil {
			slog.Warn("整理用户理解失败", "error", err)
		}
		timer.Reset(interval)
	}
}

func (e *Engine) dispatchUserMemory(ctx context.Context, interval time.Duration) error {
	var room string
	var attempts int
	// 各房间从最早未整理的真人互动顺次前进。先安排最久没轮到的房间，
	// 初次接入的多个积压房间里先选最近有真人发言的，不让一个大群占完所有批次。
	err := e.Store.db.QueryRowContext(ctx, `SELECT m.conversation_id,coalesce(f.attempts,0)
 FROM messages m LEFT JOIN user_memory_cursors c ON c.room_id=m.conversation_id
 LEFT JOIN user_memory_review_failures f ON f.room_id=m.conversation_id
 WHERE m.author_id='user' AND m.seq>coalesce(c.through_seq,0) AND coalesce(f.next_attempt_at,0)<=?
 AND NOT EXISTS (SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id)
 GROUP BY m.conversation_id ORDER BY coalesce(c.last_reviewed_at,0),max(m.seq) DESC LIMIT 1`, time.Now().UnixMilli()).Scan(&room, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = e.reviewUserMemory(ctx, room)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil || errors.Is(err, ErrUserMemoryConflict) {
		_, clearErr := e.Store.db.ExecContext(ctx, `DELETE FROM user_memory_review_failures WHERE room_id=?`, room)
		return errors.Join(err, clearErr)
	}
	// 供应商出错、解析失败或余额不足都保留原游标。等待随连续失败增长，
	// 以日为上限再检查；重启沿用等待位置，手动调高预算后也有机会继续。
	wait := interval
	for n := 0; n < attempts && wait < 24*time.Hour; n++ {
		wait *= 2
	}
	retry := time.Now().Add(min(wait, 24*time.Hour))
	_, saveErr := e.Store.db.ExecContext(ctx, `INSERT INTO user_memory_review_failures(room_id,attempts,next_attempt_at,failure) VALUES(?,?,?,?)
 ON CONFLICT(room_id) DO UPDATE SET attempts=excluded.attempts,next_attempt_at=excluded.next_attempt_at,failure=excluded.failure`, room, attempts+1, retry.UnixMilli(), err.Error())
	return fmt.Errorf("会话 %s：%w", room, errors.Join(err, saveErr))
}
