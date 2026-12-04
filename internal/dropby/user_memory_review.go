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

	"drop_by/internal/dropby/model"
)

const defaultUserMemoryBatchSize = 36

// 每次只归纳一个聊天的一批新互动。系统整理一次群聊，所有人共用来源；
// 是否允许成员读某一条，由存储层依据来源处理，与本次后台工作的身份分开。
const userMemoryReviewPrompt = `你维护的是这位真人可以查看、纠正和遗忘的长期理解。材料中的 user 是本人，其他作者是成员。结合对方先说了什么、用户如何选择或纠正，判断今后认识这个人时值得知道什么。可以涵盖他目前的生活、实际爱好、在意的问题、近期关注或与某一成员的特别约定。用户主动告知了近期打算、约定或做法，若下次相遇时仍能接着做，保留当事人能认出的名字、约定内容和适用场景，单独成条，让只参加这件事的成员也能接得上。即使它同时能修正一个普遍判断，也保留这份局部理解。孤立话题、已完成的一次委托和成员自己的猜想无需记。用户塑造某个成员的要求只说明该关系里的期望。

以新消息为更新依据，检查全体已有条目，包括看似不相关领域的支持和反例。尽量修订对应的旧条目。只有证据足够且能说明适用条件才形成跨领域推断，保留各自仍然成立的具体理解，并用 based_on 引用据此概括的条目。如果新解释撤回了原依据，要复查依赖它的结论。利用独立、简短的自然语言条目，不强行归类或量化。条目须能脱离聊天室读懂。真实观察和用户明确纠正优先于推测，区分用户身份、角色扮演、转述、计划和已发生的事。归档可能乱序。以发言时间和用户直接更正的时间判断新旧，整理时间不能刷新事实。

来源 source_ids 列全理解所依靠的消息（含解释意义所必需的上下文），不同会话的证据保留各自来源。based_on 列实际依靠的条目 ID，沿用其可见范围。同一批的新增条目可填 local_id，其他新增的理解用 based_on 引用这个临时 ID。保留独立的、较少来源也能证实的局部理解。如果要核对旧条目的原话，可以先返回 {"read_source_ids":["已有条目列出的消息ID"]}，一次列出需要的所有原话。如果输入提供 compact_entry_index，可以用 {"read_entry_ids":["条目ID"]} 取这些条目的完整依据和上次修改原因。

只输出 JSON {"changes":[...]}。无需修改返回空数组。每项使用 action：
• upsert 新增时省略 id，修订时填写原条目 id。body 写新的完整理解，kind 为 stated（真人明确告知）或 inferred（有依据的理解）。source_ids 和 based_on 填新的完整依据。reason 简述为什么这样改。可选 cues 用于下次接起这件事。对正在做的事及其中的特定约定，保留当事人平时对活动本身的叫法，以及有的话，对具体约定的叫法。下次对方很可能只提活动。普通名词在此处特指一件事时也有用。每个词须出现在 body 中，省略无关的泛词和评价。条目所述若有时限，time_scope 保留原话的时间范围；只有用户明确给出、能据发言日期确定的结束时间才填 valid_until（RFC3339）。对“最近、这几个月”等模糊范围，body 写当时何时如此、现在需确认，valid_until 留空。不要凭常识编截止日期。
• archive 带旧条目 id 和新证据 source_ids，将当时成立、如今结束的旧状态留作历史。可同时 upsert 新状态。retire 用于撤销原本就不成立的判断，带原条目 id。两种改动都用 reason 说明为何改变。
• forget 仅在本批真人明确要求忘记或不记某件事时使用。forget_request_id 指向该要求，forget_request_quote 摘录原话。id 写被遗忘的条目；尚无条目时省略 id，并在 source_ids 中列出需要遗忘的原消息。普通反例、纠错或过期使用 upsert、retire 或 archive。`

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
 FROM messages m LEFT JOIN members p ON p.id=m.author_id LEFT JOIN message_questions q ON q.message_id=m.id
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
	ID         string `json:"id"`
	Body       string `json:"body"`
	Kind       string `json:"kind"`
	At         string `json:"observed_at,omitempty"`
	Scope      string `json:"time_scope,omitempty"`
	Historical bool   `json:"historical,omitempty"`
	OwnerOnly  bool   `json:"owner_only,omitempty"`
}

type userMemoryReviewInput struct {
	Room    userMemoryRoom         `json:"room"`
	AsOf    string                 `json:"as_of"`
	Entries []UserUnderstanding    `json:"existing_understanding,omitempty"`
	Index   []userMemoryEntryIndex `json:"compact_entry_index,omitempty"`
	Before  []userMemoryMessage    `json:"earlier_context,omitempty"`
	New     []userMemoryMessage    `json:"new_messages"`
	Sources []userMemoryMessage    `json:"source_messages,omitempty"`
}

type proposedUserMemoryChange struct {
	UserMemoryChange
	ForgetRequestID    string `json:"forget_request_id,omitempty"`
	ForgetRequestQuote string `json:"forget_request_quote,omitempty"`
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
		if !errors.Is(reviewErr, ErrContextCapacity) && !errors.Is(reviewErr, model.ErrInputTooLarge) {
			return delivered, reviewErr
		}
		if len(input.New) > 1 || len(input.Before) > 0 {
			input.New = input.New[:(len(input.New)+1)/2]
			input.Before = input.Before[(len(input.Before)+1)/2:]
			continue
		}
		// 历史理解有时比一条新消息长得多。保留每条正文与时态，
		// 将可回读的修改理由、原文号和依赖关系换成按需交付。
		if len(input.Entries) > 0 && len(input.Index) == 0 {
			for _, u := range input.Entries {
				input.Index = append(input.Index, userMemoryEntryIndex{u.ID, u.Body, u.Kind, u.ObservedAt, u.TimeScope, u.Historical, u.OwnerOnly})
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
	for _, entry := range input.Entries {
		for _, id := range entry.SourceIDs {
			oldSources[id] = true
		}
	}
	for _, id := range snap.BlockedSourceIDs {
		delete(oldSources, id)
	}

	ctx = context.WithValue(ctx, modelSceneKey{}, sceneUserMemory)
	ctx = withUsageCall(ctx, usageCall{purpose: string(sceneUserMemory), room: room})
	for {
		var answer struct {
			Changes     *[]proposedUserMemoryChange `json:"changes"`
			Read        []string                    `json:"read_source_ids"`
			ReadEntries []string                    `json:"read_entry_ids"`
		}
		reply, err := e.Model.Complete(ctx, []ChatMessage{{Role: "system", Content: userMemoryReviewPrompt}, {Role: "user", Content: asJSON(input), PendingDelivery: true}}, nil, true)
		if err != nil {
			return false, err
		}
		if err = parseJSON(reply.Content, &answer); err != nil {
			return false, err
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
					for _, source := range u.SourceIDs {
						if !slices.Contains(snap.BlockedSourceIDs, source) {
							oldSources[source] = true
						}
					}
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
		changes := make([]UserMemoryChange, 0, len(*answer.Changes))
		for _, proposal := range *answer.Changes {
			change := proposal.UserMemoryChange
			for _, id := range change.SourceIDs {
				if !known[id] && !oldSources[id] && !slices.Contains(entries[change.ID].SourceIDs, id) {
					return false, fmt.Errorf("用户理解整理引用了未提供的消息 %s", id)
				}
			}
			if change.Action == "forget" {
				quote := strings.TrimSpace(proposal.ForgetRequestQuote)
				if quote == "" || !strings.Contains(human[proposal.ForgetRequestID], quote) {
					return false, fmt.Errorf("遗忘需要本批真人明确提出要求的原话")
				}
				if !slices.Contains(change.SourceIDs, proposal.ForgetRequestID) {
					change.SourceIDs = append(change.SourceIDs, proposal.ForgetRequestID)
				}
			}
			changes = append(changes, change)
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
