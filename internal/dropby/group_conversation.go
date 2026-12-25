package dropby

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

// 判断位置与正式行动的阅读位置独立：即使决定旁听，也不能让稍后的正式请求漏掉原文。
func (e *Engine) groupInterest(ctx context.Context, c Conversation, m Member, w Work, after, through int64) (bool, error) {
	// 判断在独立的读副本上运行。已经旁听过、尚未交给正式行动的原话仍是
	// 这次的背景，只有越过判断位置的新消息才列在 new_message_ids 中。
	window, err := e.Store.loadWorkingContext(c.ID, m.ID)
	if err != nil {
		return false, err
	}
	var since []int64
	if len(window.Messages) > 0 {
		since = []int64{window.Seen}
	}
	if c.LastSeq > through {
		c.LastSeq, c.LastMessage = 0, ""
	}
	input, err := e.sceneInput(c, m, w, through+1, since...)
	if err != nil {
		return false, err
	}
	arrived := withoutDelivered(input["latest_messages"].([]Message), window.Messages)
	fresh := []string{}
	for _, msg := range arrived {
		if msg.Seq > after {
			fresh = append(fresh, msg.ID)
		}
	}
	input["latest_messages"], input["new_message_ids"] = arrived, fresh
	system := ChatMessage{Role: "system", Content: "你是 " + m.Name + "。\n" + m.Profile + "\n\n" + boardGuidance + "\n以你的人格特质和相关领域画像为首要依据，判断眼前的变化有没有让你想说点什么，或做点什么。只返回 JSON 对象 {\"join\":true} 或 {\"join\":false}。"}
	messages := e.Store.startWindow(ctx, w, m.ID, window.Messages, system, ChatMessage{Role: "user", Content: asJSON(input), PendingDelivery: true})
	e.Store.dateStoredToolReceipts(messages)
	if err := e.Store.refreshBoards(c, m.ID, messages); err != nil {
		return false, err
	}
	ctx = context.WithValue(branchObservation(ctx), modelSceneKey{}, sceneQuickDecision)
	ctx = withUsageCall(ctx, workUsage(string(sceneQuickDecision), m.ID, c, w))
	noteActor(ctx, m.ID, c.ID)
	// 这是判断本人是否参与的真实阅读，即使最后选择旁听也会正常收起。
	defer e.beginActivity(Activity{WorkID: w.ID, ConversationID: c.ID, MemberID: m.ID, Kind: "read", Label: "正在读群里的新消息"})()
	response, err := e.Model.Complete(ctx, messages, nil, true)
	if err != nil {
		return false, err
	}
	var answer struct {
		Join *bool `json:"join"`
	}
	if err := parseJSON(response.Content, &answer); err != nil {
		return false, err
	}
	if answer.Join == nil {
		return false, fmt.Errorf("群聊参与判断缺少 join")
	}
	return *answer.Join, nil
}

// 判断、入队次数和待恢复的位置同一次提交；正式行动仍使用自己原有的阅读位置和断点。
func (s *Store) saveGroupDecision(ctx context.Context, c Conversation, member string, seq int64, queuedWork string, charge int) error {
	return s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO group_reply_state(conversation_id,member_id,judged_seq,entries,queued_work) VALUES(?,?,?,?,?)
   ON CONFLICT(conversation_id,member_id) DO UPDATE SET judged_seq=max(judged_seq,excluded.judged_seq),
   entries=entries+excluded.entries,queued_work=excluded.queued_work`, c.ID, member, seq, charge, queuedWork)
		return err
	})
}

// 等待者开始行动时才会由 memberAction 读取当前群聊。首次发送和行动退出
// 共用同一个完成通知，后者也覆盖静默、失败和超时。
func (e *Engine) runGroupReply(ctx context.Context, c Conversation, w Work, id string, seq int64, wait, turn *groupTurn) (int64, error) {
	defer turn.release()
	ctx = context.WithValue(ctx, groupTurnKey{}, turn)
	if wait != nil {
		if err := e.waitGroupTurn(ctx, c.ID, id, seq, wait.ready); err != nil {
			return seq, err
		}
	}
	m, err := e.Store.Member(id)
	if err != nil {
		return seq, err
	}
	if seq > 0 {
		// 一次工作里也可能接的是同伴后来发的话。保留真正的来由，恢复同一次入队时也相同。
		var author string
		err = e.Store.db.QueryRowContext(ctx, `SELECT id,body,author_id FROM messages WHERE conversation_id=? AND seq=?`, c.ID, seq).Scan(&w.SourceID, &w.Instruction, &author)
		if err != nil {
			return seq, err
		}
		if author != "user" {
			w.Kind = "followup"
		}
	}
	seen, err := e.memberAction(ctx, c, m, w)
	return max(seq, seen), err
}

type groupResult struct {
	member   string
	seq      int64
	judgment context.Context
	join     bool
	err      error
}

// dispatch 保证同一群只运行一个交流调度。这个循环串行登记位置，判断和正式行动各自并发；
// 新消息和异步判断结果都在这里汇合，最近入队者不会因为跨了两次通知而丢失。
func (e *Engine) groupConversation(parent context.Context, c Conversation, w Work) error {
	ctx, cancel := context.WithCancel(parent)
	events, unsubscribe := e.Hub.Subscribe()
	defer unsubscribe()
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	results := make(chan groupResult, len(c.MemberIDs))
	report := func(r groupResult) {
		select {
		case results <- r:
		case <-ctx.Done():
		}
	}
	judging := map[string]context.CancelFunc{}
	busy := map[string]bool{}
	attempted := map[string]bool{}
	defer func() {
		for _, id := range c.MemberIDs {
			if !attempted[id] {
				noteNotCalled(ctx, id)
			}
		}
	}()
	failedAt := map[string]int64{}
	failures := map[string]error{}
	pending, err := e.Store.pendingActions(w.ID)
	if err != nil {
		return err
	}
	var previous *groupTurn
	// 入队与计数一起落盘。即使在正式行动保存断点之前重启，也能恢复已占的位置。
	start := func(id string, seq int64, automatic, resume bool) error {
		if !resume {
			charge := 0
			if automatic {
				charge = 1
			}
			if err := e.Store.saveGroupDecision(ctx, c, id, seq, w.ID, charge); err != nil {
				return err
			}
		}
		var wait *groupTurn
		if automatic && previous != nil {
			select {
			case <-previous.ready:
			default:
				if e.drawGroupWait(100) < e.Config.GroupReplyWaitPercent {
					wait = previous
				}
			}
		}
		turn := &groupTurn{room: c.ID, ready: make(chan struct{})}
		previous = turn
		busy[id], attempted[id] = true, true
		workers.Go(func() {
			last, err := e.runGroupReply(ctx, c, w, id, seq, wait, turn)
			report(groupResult{member: id, seq: last, err: err})
		})
		return nil
	}

	first := true
	var batch []groupResult
	for {
		// 真人点名可越过未完成的判断和已有等待。恢复既有位置也不再抽模型或扣次数。
		for _, id := range c.MemberIDs {
			if busy[id] {
				continue
			}
			var seen, judged, latest int64
			var entries int
			var queued string
			err := e.Store.db.QueryRowContext(ctx, `SELECT coalesce(o.seen_seq,0),coalesce(g.judged_seq,0),coalesce(g.entries,0),coalesce(g.queued_work,''),
    (SELECT coalesce(max(seq),0) FROM messages WHERE conversation_id=? AND author_id NOT IN (?,'system'))
    FROM (SELECT 1) LEFT JOIN member_observations o ON o.conversation_id=? AND o.member_id=?
    LEFT JOIN group_reply_state g ON g.conversation_id=? AND g.member_id=?`, c.ID, id, c.ID, id, c.ID, id).Scan(&seen, &judged, &entries, &queued, &latest)
			if err != nil {
				return err
			}
			if first && (contains(pending, id) || queued == w.ID && queued != "") {
				// 旧版正式行动断点自带来由，只恢复本次入队保存的来源。
				source := int64(0)
				if queued == w.ID {
					source = judged
				}
				if err := start(id, source, false, true); err != nil {
					return err
				}
				continue
			}
			after := max(seen, judged, failedAt[id])
			if latest <= after {
				continue
			}
			mentioned, err := e.groupMentionSeq(ctx, c.ID, id, after)
			if err != nil {
				return err
			}
			if mentioned > 0 {
				if stop := judging[id]; stop != nil {
					stop()
				}
				if err := start(id, mentioned, false, false); err != nil {
					return err
				}
				continue
			}
			if judging[id] != nil || entries >= e.Config.GroupAutoReplyLimit {
				continue
			}
			m, err := e.Store.Member(id)
			if err != nil {
				return err
			}
			judgeCtx, stop := context.WithCancel(ctx)
			judging[id] = stop
			attempted[id] = true
			workers.Go(func() {
				join, err := e.groupInterest(judgeCtx, c, m, w, after, latest)
				report(groupResult{member: id, seq: latest, judgment: judgeCtx, join: join, err: err})
			})
		}
		first = false
		// 只打乱已经返回的一批，不等待慢判断。批次只有一个结果时仍衔接 previous。
		e.shuffleGroup(len(batch), func(i, j int) { batch[i], batch[j] = batch[j], batch[i] })
		for _, r := range batch {
			if r.judgment != nil {
				stop := judging[r.member]
				delete(judging, r.member)
				// 点名已接手，过时的轻量结果不再入队。
				if r.judgment.Err() != nil {
					stop()
					continue
				}
				stop()
				if r.err == nil {
					if r.join {
						if err := start(r.member, r.seq, true, false); err != nil {
							return err
						}
					} else {
						if err := e.Store.saveGroupDecision(ctx, c, r.member, r.seq, "", 0); err != nil {
							return err
						}
					}
				}
			} else {
				delete(busy, r.member)
			}
			if r.err != nil {
				failedAt[r.member] = r.seq
				failures[r.member] = r.err
			} else {
				delete(failures, r.member)
			}
		}
		if len(batch) > 0 {
			batch = batch[:0]
			continue
		}
		if len(busy)+len(judging) == 0 {
			return e.memberFailures(failures)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case room := <-events:
			if room != c.ID {
				continue
			}
		case r := <-results:
			batch = append(batch, r)
			for n := len(results); n > 0; n-- {
				batch = append(batch, <-results)
			}
		}
	}
}
