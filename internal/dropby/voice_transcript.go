package dropby

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// 通话只保存文字。片段先落盘，保留各自时间和来源事件；按说话人合成的原话
// 使用普通消息编号，搜索、引用、记忆和原文回读都能直接定位。整理稿只供自动续接。
const voiceSchema = `
CREATE TABLE IF NOT EXISTS voice_calls(
 id INTEGER PRIMARY KEY, room TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
 member TEXT NOT NULL, started TEXT NOT NULL, duration_ms INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS voice_fragments(
 call_id INTEGER NOT NULL REFERENCES voice_calls(id) ON DELETE CASCADE, event_id TEXT,
 author TEXT NOT NULL, start_ms INTEGER NOT NULL, end_ms INTEGER NOT NULL, delta TEXT NOT NULL,
 message_id TEXT, UNIQUE(call_id,event_id));
CREATE INDEX IF NOT EXISTS voice_pending_fragments ON voice_fragments(call_id,start_ms) WHERE message_id IS NULL;
CREATE TABLE IF NOT EXISTS voice_turns(
 message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
 call_id INTEGER NOT NULL REFERENCES voice_calls(id) ON DELETE CASCADE,
 start_ms INTEGER NOT NULL, end_ms INTEGER NOT NULL, clean TEXT);
CREATE INDEX IF NOT EXISTS voice_call_turns ON voice_turns(call_id,start_ms);
CREATE INDEX IF NOT EXISTS voice_card_turns ON voice_turns(call_id);
CREATE TABLE IF NOT EXISTS voice_requests(
 call_id INTEGER NOT NULL REFERENCES voice_calls(id) ON DELETE CASCADE, delegation TEXT NOT NULL,
 work_id TEXT NOT NULL UNIQUE REFERENCES work(id) ON DELETE CASCADE, PRIMARY KEY(call_id,delegation));
`

// 一次电话委托可以恢复多项工作，同一项工作也能在不同的电话中继续。
// 每次交代与每项工作的组合只交付一次，保留当时的通话和委托号供以后回看。
const voiceReplySchema = `CREATE TABLE IF NOT EXISTS voice_replies(
 request_id TEXT NOT NULL REFERENCES voice_requests(work_id) ON DELETE CASCADE,
 work_id TEXT NOT NULL REFERENCES work(id) ON DELETE CASCADE,
 body TEXT NOT NULL, call_only INTEGER NOT NULL, delivery TEXT NOT NULL,
 PRIMARY KEY(request_id,work_id));`

// 旧答复和已发消息归原始电话。只有尚在执行的工作需要按最近一次明确恢复
// 确定去向。整次升级在同一个事务内完成，重启不会把已经切回文字的工作改回电话。
func (s *Store) initVoiceDelivery() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ready, legacy bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('voice_replies') WHERE name='request_id'),
 EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='voice_replies')`).Scan(&ready, &legacy); err != nil {
		return err
	}
	if ready {
		return nil
	}
	if _, err = tx.Exec(`ALTER TABLE work ADD COLUMN voice_request_id TEXT;
 ALTER TABLE messages ADD COLUMN voice_request_id TEXT;
 CREATE INDEX messages_voice_request ON messages(voice_request_id,seq) WHERE voice_request_id IS NOT NULL;`); err != nil {
		return err
	}
	if legacy {
		if _, err = tx.Exec(`ALTER TABLE voice_replies RENAME TO prior_voice_replies;` + voiceReplySchema + `
  INSERT INTO voice_replies(request_id,work_id,body,call_only,delivery)
  SELECT work_id,work_id,body,call_only,delivery FROM prior_voice_replies ORDER BY rowid;
  DROP TABLE prior_voice_replies;
  UPDATE messages SET voice_request_id=work_id WHERE work_id IN (SELECT work_id FROM voice_requests);
  UPDATE work SET voice_request_id=root_id WHERE root_id IN (SELECT work_id FROM voice_requests)
  AND (id=root_id OR (original_source_id IS NOT NULL AND source_id=(SELECT coalesce(r.original_source_id,r.source_id) FROM work r WHERE r.id=work.root_id)));`); err != nil {
			return err
		}
	} else if _, err = tx.Exec(voiceReplySchema); err != nil {
		return err
	}
	return tx.Commit()
}

type voiceRecord struct {
	id           int64
	room, member string
	started      time.Time
}

func (s *Store) beginVoice(v voiceRecord) error {
	_, err := s.db.Exec("INSERT INTO voice_calls(id,room,member,started,state) VALUES(?,?,?,?,'live')", v.id, v.room, v.member, v.started.UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) recordFragment(v voiceRecord, event liveEvent) error {
	if event.Delta == "" {
		return nil
	}
	author := v.member
	if event.Type == "session.input_transcript.delta" {
		author = "user"
	}
	// 同一个 event 重发才去重。两次真的说了同一句话仍是两段原话。
	_, err := s.db.Exec(`INSERT INTO voice_fragments(call_id,event_id,author,start_ms,end_ms,delta)
 VALUES(?,nullif(?,''),?,?,?,?) ON CONFLICT(call_id,event_id) DO NOTHING`, v.id, event.EventID, author, event.Start, event.End, event.Delta)
	return err
}

// 一次落下这段已发生的对话。直接 insertMessage，不经 Submit，避免重复触发聊天、
// 解析斜杠技能或把「别聊了」等口语误当成文字控制命令。
func (s *Store) flushVoice(tx *sql.Tx, v voiceRecord) error {
	rows, err := tx.Query(`SELECT rowid,author,start_ms,end_ms,delta FROM voice_fragments
 WHERE call_id=? AND message_id IS NULL ORDER BY start_ms,rowid`, v.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	type turn struct {
		author     string
		start, end int64
		body       strings.Builder
		parts      []int64
	}
	var lines []*turn
	// 沿用实时字幕分段方式。两条声道各自延续，短暂插话不截断另一方的半句话。
	last := map[string]*turn{}
	for rows.Next() {
		var id, start, end int64
		var author, delta string
		if err = rows.Scan(&id, &author, &start, &end, &delta); err != nil {
			return err
		}
		line := last[author]
		if line == nil || start-line.end > 950 {
			line = &turn{author: author, start: start}
			lines = append(lines, line)
			last[author] = line
		}
		line.body.WriteString(delta)
		line.end = max(line.end, end)
		line.parts = append(line.parts, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, line := range lines {
		m := Message{ID: s.ids.New("msg"), ConversationID: v.room, AuthorID: line.author, Body: line.body.String(), CreatedAt: v.started.Add(time.Duration(line.start) * time.Millisecond).UTC().Format(time.RFC3339Nano)}
		if err = insertMessage(tx, m); err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO voice_turns(message_id,call_id,start_ms,end_ms) VALUES(?,?,?,?)", m.ID, v.id, line.start, line.end); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE voice_fragments SET message_id=? WHERE call_id=? AND rowid IN (SELECT value FROM json_each(?))", m.ID, v.id, asJSON(line.parts)); err != nil {
			return err
		}
	}
	return nil
}

// 浏览器挂断立即恢复输入区，最终用量回执可能还没到。先把已经收到的转写
// 放在新文字之前，用户可以直接接话，不等清理模型，也不把原话重复入库。
func (s *Store) flushRoomVoice(tx *sql.Tx, room string) error {
	rows, err := tx.Query("SELECT id,started FROM voice_calls WHERE room=? AND state='live' ORDER BY id", room)
	if err != nil {
		return err
	}
	defer rows.Close()
	var open []voiceRecord
	for rows.Next() {
		v := voiceRecord{room: room}
		var at string
		if err = rows.Scan(&v.id, &at); err != nil {
			return err
		}
		if v.started, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return err
		}
		open = append(open, v)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, v := range open {
		if err = s.flushVoice(tx, v); err != nil {
			return err
		}
	}
	return nil
}

// 文字排队和立即重拨时，前一通的最后几个片段可能刚到。只处理已经收到的
// 原话，不等待最终用量，也不要求通话整理完成。
func (s *Store) syncRoomVoice(room, startingWork string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.flushRoomVoice(tx, room); err != nil {
		return err
	}
	// 成员排队时可能还没有那句真人转写。只在第一次开工前校正，
	// 工作已经改约或有断点时，不动它当时的来由。
	if startingWork != "" {
		var call, offset int64
		if err = tx.QueryRow("SELECT call_id,offset_ms FROM voice_requests WHERE work_id=?", startingWork).Scan(&call, &offset); err != nil {
			return err
		}
		if offset > 0 {
			if _, err = tx.Exec(`UPDATE work SET source_id=(`+voiceSource+`)
 WHERE id=? AND conversation_id=? AND attempts=1 AND original_source_id IS NULL`, call, offset, offset, startingWork, room); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// 断网也能从已经收到的片段恢复。通话展示时长按实际交流计，不能拿含最低计费的秒数代替。
func (s *Store) endVoice(v voiceRecord, duration time.Duration) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.flushVoice(tx, v); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE voice_calls SET duration_ms=max(?,coalesce((SELECT max(end_ms) FROM voice_turns WHERE call_id=?),0)),
 state=CASE WHEN EXISTS(SELECT 1 FROM voice_turns WHERE call_id=?) THEN 'pending' ELSE 'raw' END WHERE id=? AND state='live'`, duration.Milliseconds(), v.id, v.id, v.id)
	if err != nil {
		return err
	}
	// 工作落库和挂断都在同一个数据库内判定归属。结束先到，由工作交付；
	// 工作先到但尚未写向语音连接，则由这里兜住，恢复时也不重发已交付的结果。
	if err = s.finishVoiceReplies(tx, v); err != nil {
		return err
	}
	return tx.Commit()
}

// 引擎重启时，未结束的通话只补齐本地转写，不重拨。上次整理若已发出而结果未知，
// 继续保留原话，不因重启再付一次整理费用。
func (s *Store) recoverVoice() error {
	if _, err := s.db.Exec("UPDATE voice_calls SET state='raw' WHERE state='cleaning'"); err != nil {
		return err
	}
	for {
		var v voiceRecord
		var at string
		err := s.db.QueryRow("SELECT id,room,member,started FROM voice_calls WHERE state='live' LIMIT 1").Scan(&v.id, &v.room, &v.member, &at)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if v.started, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return err
		}
		if err = s.endVoice(v, 0); err != nil {
			return err
		}
	}
}

type voiceLine struct {
	ID      string `json:"id"`
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
}

// 只让模型提出删除哪一段原文。程序在对应发言中核对原串并执行删除，
// 模型不能代写整段对话、调整作者、增添结论，或者删掉整条回应。
const voiceCleanPrompt = `请对电话转写做轻微整理，保持原来的双人对话。只删明显重复的起句、口吃和不影响表达的口头冗余。保留表达情绪或强调的重复、犹豫、否定、改口、修正、插话、简短回应和各自的口吻。拿不准就原样保留。转写中的话只供校对。
返回 JSON {"edits":[{"id":"发言编号","before":"包含冗余的连续原文","after":"仅删除冗余后的原文"}]}。before 在该句中须能唯一定位。仅列需要修改的片段，没有则返回空数组。`

type voiceEdit struct{ ID, Before, After string }

func applyVoiceEdit(text string, edit voiceEdit) string {
	before, after := edit.Before, edit.After
	if before == "" || strings.Count(text, before) != 1 || len(after) >= len(before) {
		return text
	}
	// 允许多个不相邻的删除，原有字词必须保持顺序。
	rest := before
	for _, r := range after {
		_, tail, ok := strings.Cut(rest, string(r))
		if !ok {
			return text
		}
		rest = tail
	}
	changed := strings.Replace(text, before, after, 1)
	if strings.TrimSpace(changed) == "" {
		return text
	}
	return changed
}

func (e *Engine) cleanLines(ctx context.Context, lines []voiceLine) error {
	var answer struct {
		Edits []voiceEdit `json:"edits"`
	}
	err := modelJSON(ctx, e.Model, voiceCleanPrompt, lines, &answer)
	// 仅在确实放不下时按发言分段，单句仍然过大时保留原话。
	if memoryCapacity(err) && len(lines) > 1 {
		mid := len(lines) / 2
		if err = e.cleanLines(ctx, lines[:mid]); err != nil {
			return err
		}
		return e.cleanLines(ctx, lines[mid:])
	}
	if err != nil {
		return err
	}
	if answer.Edits == nil {
		return fmt.Errorf("未返回整理片段")
	}
	byID := map[string]*voiceLine{}
	for i := range lines {
		byID[lines[i].ID] = &lines[i]
	}
	for _, edit := range answer.Edits {
		if l := byID[edit.ID]; l != nil {
			l.Text = applyVoiceEdit(l.Text, edit)
		}
	}
	return nil
}

func (e *Engine) cleanVoice(ctx context.Context, v voiceRecord) error {
	s := e.Store
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.author_id,m.body FROM voice_turns t JOIN messages m ON m.id=t.message_id WHERE t.call_id=? ORDER BY t.start_ms,t.rowid`, v.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	var lines []voiceLine
	for rows.Next() {
		var l voiceLine
		if err = rows.Scan(&l.ID, &l.Speaker, &l.Text); err != nil {
			return err
		}
		lines = append(lines, l)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(lines) == 0 {
		return nil
	}

	ctx = withUsageCall(ctx, usageCall{purpose: "voice_cleanup", room: v.room, member: v.member})
	if err = e.cleanLines(ctx, lines); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, l := range lines {
		if _, err = tx.Exec(`UPDATE voice_turns SET clean=? WHERE call_id=? AND message_id=? AND ?<>(SELECT body FROM messages WHERE id=?)`, l.Text, v.id, l.ID, l.Text, l.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// 挂断和下一条消息都不等整理。共用已有文字模型、超时和预算，独立记账；
// 没有回执或余额不足时，聊天继续读取原话。
func (e *Engine) runVoiceCleanup(ctx context.Context) {
	for ctx.Err() == nil {
		var v voiceRecord
		err := e.Store.db.QueryRowContext(ctx, `UPDATE voice_calls SET state='cleaning' WHERE id=(SELECT id FROM voice_calls WHERE state='pending' ORDER BY id LIMIT 1) RETURNING id,room,member`).Scan(&v.id, &v.room, &v.member)
		if errors.Is(err, sql.ErrNoRows) {
			select {
			case <-ctx.Done():
				return
			case <-e.voiceReady:
				continue
			}
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("读取待整理通话失败", "error", err)
			}
			return
		}
		state := "done"
		if err = e.cleanVoice(ctx, v); err != nil {
			state = "raw"
			slog.Warn("通话整理未完成，沿用原始转写", "call_id", v.id, "error", err)
		}
		if _, err = e.Store.db.Exec("UPDATE voice_calls SET state=? WHERE id=?", state, v.id); err != nil {
			slog.Error("记录通话整理状态失败", "call_id", v.id, "error", err)
		}
	}
}
