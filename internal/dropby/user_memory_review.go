package dropby

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

const defaultUserMemoryInterval = 8 * time.Hour

const userMemoryReviewPrompt = `你负责整理和维护对真人用户的记忆。消息中 author_id 为 user 的是本人。

记忆的目的是通过长期相处，逐渐了解本人，让今后的交流、建议和行动更符合本人的实际情况和心意。

具体事情及其经过已有原始记录。判断是否值得记忆时，想一想，这些交流让你更加了解了本人，还是仅仅更加了解了他正在处理或谈论的事情？日常交流大多围绕具体事情展开，即使有大量交流，也可能没有值得记忆的新认识。记忆正文只写对本人的认识，具体事例留作依据。

本人明确告知的重要信息、偏好和约定，一次就可能值得记住。结合语境区分本人自述、转述、假设、角色扮演以及他人的猜测。特定情境下的要求，即使反复表达，也不一定代表本人的一贯偏好。

有些信息单独看并不起眼，却可能在多次交流中逐渐显现。留意本人如何表达、选择、取舍、否决和纠正，从中了解本人的习惯、喜好与反感、在意的事情，以及希望别人如何与自己相处。

使用 recall 主动召回相关的历史记录及其上下文，寻找过去可能未被记下的相似或相反表现。也要回查已有记忆及其依据，看看新的信息能否印证、补充、修正甚至推翻过去的认识。按大意搜索时，每次围绕一件事，避免无关话题干扰匹配。

不同话题下的表现可能反映出相同的偏好或判断标准。尝试理解这些表现背后的共同点，以及它们在什么情况下成立、什么情况下例外。保留影响判断的必要条件，别把个别事例中的细节当成固定标准，也不要用笼统的性格标签代替具体的了解。

已有的局部认识能够支持更深一层的判断时，可以引用这些记忆作为依据。局部认识本身仍有独立价值的，予以保留。

结合新的了解，使用 remember 维护记忆。尊重本人明确提出的记忆、订正和遗忘要求。复查已有改动对其他认识的影响，让记忆随着了解的深入而更加准确、精炼。

chats 按聊天分组，new_messages 是新交流，earlier_context 是前文，source_messages 是被引用的原话。entry_changes 是本人或成员已做的改动，affected_ids 是受影响的条目。
compact_entry_index 是记忆目录。observed_at 是依据时间，corrected_at 是本人订正时间，historical 表示已属历史。重读旧材料时留意 prior_corrections 中已纠正的误解。

整理完成后返回 JSON {"done":true}。`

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

// 每批先提供跨领域目录。保留当事人的措辞、时间和关联，出处与修改理由按需读取。
// 模型可读取需要的完整条目，证据列表及旧修改理由不必每次重复传输。
type userMemoryEntryIndex struct {
	ID          string   `json:"id"`
	Body        string   `json:"body,omitempty"`
	Kind        string   `json:"kind"`
	At          string   `json:"observed_at,omitempty"`
	Scope       string   `json:"time_scope,omitempty"`
	BasedOn     []string `json:"based_on,omitempty"`
	ValidUntil  string   `json:"valid_until,omitempty"`
	CorrectedAt string   `json:"corrected_at,omitempty"`
	Historical  bool     `json:"historical,omitempty"`
}

type userMemoryChat struct {
	Room    userMemoryRoom      `json:"room"`
	Before  []userMemoryMessage `json:"earlier_context,omitempty"`
	New     []userMemoryMessage `json:"new_messages"`
	Sources []userMemoryMessage `json:"source_messages,omitempty"`
}

type userMemoryReviewInput struct {
	AsOf        string                 `json:"as_of"`
	Chats       []userMemoryChat       `json:"chats,omitempty"`
	Events      []userMemoryEvent      `json:"entry_changes,omitempty"`
	Index       []userMemoryEntryIndex `json:"compact_entry_index,omitempty"`
	Corrections []userMemoryCorrection `json:"prior_corrections,omitempty"`
	IndexPage   *userMemoryIndexPage   `json:"index_page,omitempty"`
	PageNote    string                 `json:"page_note,omitempty"`
	SourceNote  string                 `json:"source_note,omitempty"`
}

// 查找所有尚未处理的真人互动。八小时只是唤醒间隔，不作为查询的起点。
// 分组保留每段对话中的“你”和回复关系，所有组一起交给同一整理者。
func (s *Store) reviewChats(ctx context.Context, snap UserMemorySnapshot) ([]userMemoryChat, error) {
	var chats []userMemoryChat
	for _, id := range snap.Rooms {
		room, err := s.userMemoryRoom(ctx, id)
		if err != nil {
			return nil, err
		}
		// 跨轮带上上一次真人发言和随后的回应，避免只看到“第二个”。
		end := snap.Cursors[id]
		messages, err := s.userMemoryMessages(ctx, `m.conversation_id=? AND m.seq<=? AND m.seq>=
  coalesce((SELECT max(seq) FROM messages WHERE conversation_id=? AND author_id='user' AND seq<=?),0) ORDER BY m.seq`, id, snap.ThroughSeq, id, end)
		if err != nil {
			return nil, err
		}
		start := slices.IndexFunc(messages, func(m userMemoryMessage) bool { return m.Seq > end && m.Author == "user" })
		if start < 0 {
			continue
		}
		chat := userMemoryChat{Room: room, Before: messages[:start], New: messages[start:]}
		seen := map[string]bool{}
		for _, m := range messages {
			seen[m.ID] = true
		}
		var missing []string
		for _, m := range chat.New {
			if m.Reply != "" && !seen[m.Reply] {
				missing = append(missing, m.Reply)
			}
		}
		if len(missing) > 0 {
			chat.Sources, err = s.userMemoryMessages(ctx, "m.conversation_id=? AND m.id IN (SELECT value FROM json_each(?)) ORDER BY m.seq", id, asJSON(missing))
			if err != nil {
				return nil, err
			}
		}
		chats = append(chats, chat)
	}
	return chats, nil
}

func (e *Engine) reviewUserMemory(ctx context.Context) (bool, error) {
	snap, err := e.Store.UserMemorySnapshot(ctx)
	if err != nil {
		return false, err
	}
	chats, err := e.Store.reviewChats(ctx, snap)
	if err != nil || len(chats) == 0 && len(snap.Pending) == 0 {
		return false, err
	}
	input := userMemoryReviewInput{AsOf: time.Now().Format(time.RFC3339), Chats: chats, Events: snap.Pending}
	for _, u := range snap.Entries {
		input.Index = append(input.Index, userMemoryEntryIndex{ID: u.ID, Body: u.Body, Kind: u.Kind, At: u.ObservedAt,
			Scope: u.TimeScope, ValidUntil: u.ValidUntil, CorrectedAt: u.CorrectedAt, Historical: u.Historical,
			BasedOn: u.BasedOn})
	}

	through := map[string]int64{}
	known := map[string]bool{}
	for _, chat := range chats {
		for _, group := range [][]userMemoryMessage{chat.Before, chat.New, chat.Sources} {
			for _, m := range group {
				known[m.ID] = true
			}
		}
		through[chat.Room.ID] = chat.New[len(chat.New)-1].Seq
	}
	for _, u := range snap.Entries {
		if u.Kind == "requested" {
			for _, id := range u.SourceIDs {
				known[id] = true
			}
		}
	}
	call := usageCall{purpose: string(sceneUserMemory)}
	if len(chats) == 1 {
		call.room = chats[0].Room.ID
	}
	ctx = withUsageCall(context.WithValue(ctx, modelSceneKey{}, sceneUserMemory), call)
	window := userMemoryReviewWindow{engine: e, epoch: snap.Epoch, notes: snap.Corrections}
	input.Corrections = relatedCorrections(snap.Corrections, known)
	for {
		var answer struct {
			Done      bool   `json:"done"`
			ReadIndex *int   `json:"read_index_offset"`
			PageNote  string `json:"page_note"`
		}
		reply, err := window.complete(ctx, e.Model, input)
		if err != nil {
			return false, err
		}
		if err = parseJSON(reply.Content, &answer); err != nil {
			return false, err
		}
		if answer.ReadIndex != nil {
			if !window.paged || *answer.ReadIndex < 0 || *answer.ReadIndex >= len(input.Index) {
				return false, fmt.Errorf("档案目录没有这个位置 %d", *answer.ReadIndex)
			}
			window.offset, window.pageNote = *answer.ReadIndex, answer.PageNote
			continue
		}
		if !answer.Done {
			return false, fmt.Errorf("整理未确认完成，未移动游标")
		}
		if err := e.Store.ApplyUserMemory(ctx, snap, through, nil); err != nil {
			return false, err
		}
		return true, nil
	}
}

// 调度时钟与各聊天的消息进度独立。首次安装从启动开始计时，已有进度则沿用
// 上次整理时间。错过多个周期只补一轮，失败保留全部未处理内容到下次重试。
func (s *Store) userMemoryDelay(ctx context.Context, interval time.Duration) (time.Duration, error) {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO user_memory_schedule(singleton,last_run)
        SELECT 1,coalesce(nullif(max(last_reviewed_at),0),?) FROM user_memory_cursors`, time.Now().UnixNano())
	if err != nil {
		return 0, err
	}
	var last int64
	if err = s.db.QueryRowContext(ctx, "SELECT last_run FROM user_memory_schedule WHERE singleton=1").Scan(&last); err != nil {
		return 0, err
	}
	return max(0, time.Until(time.Unix(0, last).Add(interval))), nil
}

func (e *Engine) runUserMemory(ctx context.Context) {
	interval := e.Config.UserMemoryInterval
	if interval <= 0 {
		interval = defaultUserMemoryInterval
	}
	delay, err := e.Store.userMemoryDelay(ctx, interval)
	if err != nil {
		slog.Warn("读取上次记忆整理时间失败", "error", err)
		delay = interval
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if _, err := e.reviewUserMemory(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("整理用户理解失败，保留未处理内容", "error", err)
		}
		if ctx.Err() != nil {
			return
		}
		if _, err := e.Store.db.ExecContext(ctx, "INSERT OR REPLACE INTO user_memory_schedule(singleton,last_run) VALUES(1,?)", time.Now().UnixNano()); err != nil {
			slog.Warn("记录记忆整理时间失败", "error", err)
		}
		timer.Reset(interval)
	}
}
