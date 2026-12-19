package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	ErrUserMemoryConflict       = errors.New("这份了解刚有变化，请重新读取")
	ErrInvalidUserUnderstanding = errors.New("对用户的了解无效")
)

// 真人是这一份档案的所有者。旧的个人经历仍可从 memories 回读。
// SourceIDs 是直接依据，BasedOn 保留推断所依赖的独立判断；两者都能影响可见对象。
type UserUnderstanding struct {
	RequestedIn   string   `json:"request_message_id,omitempty"` // 本人明确要求记住或遵守的原话。
	ID            string   `json:"id"`
	Body          string   `json:"body,omitempty"`
	Kind          string   `json:"kind"`
	SourceIDs     []string `json:"source_ids,omitempty"`
	BasedOn       []string `json:"based_on,omitempty"`
	TimeScope     string   `json:"time_scope,omitempty"`
	ValidUntil    string   `json:"valid_until,omitempty"`
	ObservedAt    string   `json:"observed_at,omitempty"`  // 真人最近一次提供依据的时间。整理发生的时间不能刷新它。
	CorrectedAt   string   `json:"corrected_at,omitempty"` // 本人编辑档案的时间，可能远晚于被纠正的旧事。
	Reason        string   `json:"reason,omitempty"`
	Revision      int      `json:"revision"`
	Shared        bool     `json:"shared"`                    // 真人明确共享的是当前版本的结论。
	OwnerOnly     bool     `json:"owner_only,omitempty"`      // 含本人在个人中心私下告知的依据。
	Historical    bool     `json:"historical,omitempty"`      // 用户明确说明某状态结束时存为历史；确定截止时刻也可在读取时生效。
	ExpiredByDate bool     `json:"expired_by_date,omitempty"` // 到期造成的历史状态，订正同一次事件的截止日时可以重算。
}

type UserUnderstandingTiming struct {
	TimeScope  string `json:"time_scope,omitempty"`
	ValidUntil string `json:"valid_until,omitempty"`
}

type UserMemorySnapshot struct {
	Epoch            int64
	Cursors          map[string]int64
	ThroughSeq       int64
	Rooms            []string
	Pending          []userMemoryEvent
	PendingThrough   int64
	Entries          []UserUnderstanding
	BlockedSourceIDs []string
	Corrections      []storedMemoryCorrection
}

type UserMemoryChange struct {
	Action           string   `json:"action"`
	ID               string   `json:"id,omitempty"`
	Body             string   `json:"body,omitempty"`
	Kind             string   `json:"kind,omitempty"`
	SourceIDs        []string `json:"source_ids,omitempty"`
	BasedOn          []string `json:"-"` // 工具共用 source_ids，解析后分开维护聊天出处与条目依赖。
	ValidUntil       *string  `json:"valid_until,omitempty"`
	Reason           string   `json:"reason,omitempty"`
	MergeIDs         []string `json:"merge_ids,omitempty"`
	RemoveSourceIDs  []string `json:"remove_source_ids,omitempty"`
	RequestMessageID string   `json:"-"` // 从工具的 source_ids 首项取得，单独保存提出要求的出处。
}

func (s *Store) initUserUnderstanding() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS user_understandings(id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS user_memory_epoch(singleton INTEGER PRIMARY KEY CHECK(singleton=1), epoch INTEGER NOT NULL, withdrawals INTEGER NOT NULL DEFAULT 0);
INSERT OR IGNORE INTO user_memory_epoch(singleton,epoch) VALUES(1,0);
CREATE TABLE IF NOT EXISTS user_memory_cursors(room_id TEXT PRIMARY KEY REFERENCES conversations(id), through_seq INTEGER NOT NULL, last_reviewed_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS user_memory_blocked_sources(message_id TEXT PRIMARY KEY REFERENCES messages(id));
CREATE TABLE IF NOT EXISTS user_memory_source_excerpts(message_id TEXT PRIMARY KEY REFERENCES messages(id), body TEXT NOT NULL);
CREATE VIEW IF NOT EXISTS user_memory_messages AS
 SELECT m.seq,m.id,m.conversation_id,m.author_id,coalesce(e.body,m.body) AS body,
 m.reply_to,m.mentions,m.evidence,m.notify,m.created_at
 FROM messages m LEFT JOIN user_memory_source_excerpts e ON e.message_id=m.id;
CREATE TABLE IF NOT EXISTS user_memory_schedule(singleton INTEGER PRIMARY KEY CHECK(singleton=1), last_run INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS user_memory_pending(seq INTEGER PRIMARY KEY AUTOINCREMENT, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS user_memory_corrections(id TEXT PRIMARY KEY, data TEXT NOT NULL);
`)
	return err
}

func userUnderstandingAt(u UserUnderstanding, asOf time.Time) UserUnderstanding {
	// 明确结束的事保持归档。
	// 只因到期而结束的记录可按更正后的日期重算；单纯清空日期不重新确认近况。
	if !u.Historical || u.ExpiredByDate {
		if end, err := time.Parse(time.RFC3339, u.ValidUntil); err == nil {
			u.Historical = !asOf.Before(end)
			u.ExpiredByDate = u.Historical
		}
	}
	return u
}

func loadUnderstandings(ctx context.Context, tx *sql.Tx) ([]UserUnderstanding, error) {
	return memoryRows[UserUnderstanding](ctx, tx, "SELECT data FROM user_understandings ORDER BY rowid")
}

func memoryRows[T any](ctx context.Context, tx *sql.Tx, query string, args ...any) ([]T, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []T{}
	for rows.Next() {
		var raw []byte
		var u T
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &u); err != nil {
			return nil, err
		}
		items = append(items, u)
	}
	return items, rows.Err()
}

func understandingIndex(entries []UserUnderstanding) map[string]UserUnderstanding {
	byID := make(map[string]UserUnderstanding, len(entries))
	for _, u := range entries {
		byID[u.ID] = u
	}
	return byID
}

// 真人看全档。成员只有亲历全部直接与间接依据才能自然形成该判断；也可由真人
// 单独分享某一结论。后一情形不会随正文附赠私聊消息号、推断关系或可能引用原话的修改理由。
func (s *Store) UserUnderstandings(ctx context.Context, memberID string, asOf time.Time) ([]UserUnderstanding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return visibleUserUnderstandings(ctx, tx, memberID, asOf, "")
}

// 搜索与个人中心共用同一次快照内的可见性判断。指定房间时只返回有可见依据
// 源于该房间的条目，多房间推断仍须先满足全部依据的读取条件。
func visibleUserUnderstandings(ctx context.Context, tx *sql.Tx, memberID string, asOf time.Time, room string) ([]UserUnderstanding, error) {
	entries, err := loadUnderstandings(ctx, tx)
	if err != nil {
		return nil, err
	}
	// 真人中心和成员工具都从近期线索读起；不同房间记录的时间可携带不同时区。
	slices.SortStableFunc(entries, func(a, b UserUnderstanding) int {
		x, _ := time.Parse(time.RFC3339, a.ObservedAt)
		y, _ := time.Parse(time.RFC3339, b.ObservedAt)
		return y.Compare(x)
	})
	if memberID == "" {
		if room != "" {
			ids, err := memoryRows[string](ctx, tx, `WITH RECURSIVE linked(id) AS (
                SELECT u.id FROM user_understandings u,json_each(u.data,'$.source_ids') j JOIN messages m ON m.id=j.value
                WHERE m.conversation_id=? AND NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id)
                UNION SELECT u.id FROM user_understandings u,json_each(u.data,'$.based_on') b JOIN linked ON linked.id=b.value)
                SELECT json_quote(id) FROM linked`, room)
			if err != nil {
				return nil, err
			}
			entries = slices.DeleteFunc(entries, func(u UserUnderstanding) bool { return !slices.Contains(ids, u.ID) })
		}
		for i, u := range entries {
			entries[i] = userUnderstandingAt(u, asOf)
		}
		return entries, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT j.value,m.conversation_id FROM user_understandings u,
		json_each(u.data,'$.source_ids') j JOIN messages m ON m.id=j.value
		JOIN participants p ON p.conversation_id=m.conversation_id WHERE p.member_id=?
  AND NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id)`, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accessible := map[string]string{}
	for rows.Next() {
		var id, sourceRoom string
		if err := rows.Scan(&id, &sourceRoom); err != nil {
			return nil, err
		}
		accessible[id] = sourceRoom
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}

	index := understandingIndex(entries)
	known := map[string]bool{}
	inRoom := map[string]bool{}
	var knowsEvidence func(UserUnderstanding) bool
	knowsEvidence = func(u UserUnderstanding) bool {
		if visible, ok := known[u.ID]; ok {
			return visible
		}
		known[u.ID] = false // 多个推断可能共用依据，也缓存下方提前返回的不可读结果。
		if u.OwnerOnly || len(u.SourceIDs)+len(u.BasedOn) == 0 {
			return false
		}
		for _, id := range u.SourceIDs {
			if _, ok := accessible[id]; !ok {
				return false
			}
			if room != "" && accessible[id] == room {
				inRoom[u.ID] = true
			}
		}
		for _, id := range u.BasedOn {
			base, ok := index[id]
			// 由本人分享的无聊天来源自述可作依据；有私聊来源的分享只授权这句结论。
			if !ok {
				return false
			}
			if base.Shared && len(base.SourceIDs)+len(base.BasedOn) == 0 {
				continue
			}
			if !knowsEvidence(base) {
				return false
			}
			if inRoom[base.ID] {
				inRoom[u.ID] = true
			}
		}
		known[u.ID] = true
		return true
	}
	result := []UserUnderstanding{}
	for _, u := range entries {
		if !knowsEvidence(u) {
			if !u.Shared || room != "" {
				continue
			}
			u.SourceIDs, u.BasedOn, u.Reason, u.CorrectedAt, u.RequestedIn = nil, nil, "", "", ""
		} else if room != "" && !inRoom[u.ID] {
			continue
		}
		result = append(result, userUnderstandingAt(u, asOf))
	}
	return result, nil
}

// 消息上界、各聊天进度、待复查事件和条目使用同一快照。生成期间新来的消息留给下轮。
func (s *Store) UserMemorySnapshot(ctx context.Context) (UserMemorySnapshot, error) {
	snapshot := UserMemorySnapshot{Cursors: map[string]int64{}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snapshot, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT epoch, coalesce((SELECT max(seq) FROM messages),0),
        coalesce((SELECT max(seq) FROM user_memory_pending),0) FROM user_memory_epoch`).Scan(&snapshot.Epoch, &snapshot.ThroughSeq, &snapshot.PendingThrough)
	if err != nil {
		return snapshot, err
	}
	positions, err := tx.QueryContext(ctx, "SELECT room_id,through_seq FROM user_memory_cursors")
	if err != nil {
		return snapshot, err
	}
	defer positions.Close()
	for positions.Next() {
		var id string
		var pos int64
		if err := positions.Scan(&id, &pos); err != nil {
			return snapshot, err
		}
		snapshot.Cursors[id] = pos
	}
	if err := positions.Err(); err != nil {
		return snapshot, err
	}
	// 在同一个快照中用各聊天自己的进度寻找积压。只有成员发言的聊天无需读取正文。
	snapshot.Rooms, err = memoryRows[string](ctx, tx, `SELECT json_quote(m.conversation_id)
 FROM messages m LEFT JOIN user_memory_cursors c ON c.room_id=m.conversation_id
 WHERE m.author_id='user' AND m.seq>coalesce(c.through_seq,0)
 AND NOT EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id)
 GROUP BY m.conversation_id ORDER BY min(m.seq)`)
	if err != nil {
		return snapshot, err
	}
	snapshot.Pending, err = memoryRows[userMemoryEvent](ctx, tx, "SELECT data FROM user_memory_pending ORDER BY seq")
	if err != nil {
		return snapshot, err
	}
	snapshot.Entries, err = loadUnderstandings(ctx, tx)
	if err != nil {
		return snapshot, err
	}
	at := time.Now()
	for i, u := range snapshot.Entries {
		snapshot.Entries[i] = userUnderstandingAt(u, at)
	}
	snapshot.Corrections, err = memoryRows[storedMemoryCorrection](ctx, tx, "SELECT data FROM user_memory_corrections ORDER BY rowid")
	if err != nil {
		return snapshot, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT message_id FROM user_memory_blocked_sources ORDER BY rowid")
	if err != nil {
		return snapshot, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return snapshot, err
		}
		snapshot.BlockedSourceIDs = append(snapshot.BlockedSourceIDs, id)
	}
	return snapshot, rows.Err()
}

func validateUnderstanding(body string, timing UserUnderstandingTiming) error {
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("%w：正文为空", ErrInvalidUserUnderstanding)
	}
	if timing.ValidUntil != "" {
		if _, err := time.Parse(time.RFC3339, timing.ValidUntil); err != nil {
			return fmt.Errorf("%w：明确的截止时刻需要 RFC3339 日期和时区", ErrInvalidUserUnderstanding)
		}
	}
	return nil
}

func saveUnderstanding(ctx context.Context, tx *sql.Tx, u UserUnderstanding) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO user_understandings(id,data) VALUES(?,?)
		ON CONFLICT(id) DO UPDATE SET data=excluded.data`, u.ID, asJSON(u))
	return err
}

func commitUnderstanding(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "UPDATE user_memory_epoch SET epoch=epoch+1"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) AddUserUnderstanding(ctx context.Context, body string, shared bool, when UserUnderstandingTiming) (UserUnderstanding, error) {
	if err := validateUnderstanding(body, when); err != nil {
		return UserUnderstanding{}, err
	}
	u := UserUnderstanding{ID: s.ids.New("understanding"), Body: strings.TrimSpace(body), Kind: "stated", OwnerOnly: true, Shared: shared, Revision: 1, ObservedAt: now(), TimeScope: when.TimeScope, ValidUntil: when.ValidUntil, Reason: "本人主动告知"}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return UserUnderstanding{}, err
	}
	defer tx.Rollback()
	if err = saveUnderstanding(ctx, tx, u); err != nil {
		return UserUnderstanding{}, err
	}
	if err = queueUserMemoryEvent(ctx, tx, u.ID, "created", "user"); err != nil {
		return UserUnderstanding{}, err
	}
	return userUnderstandingAt(u, time.Now()), commitUnderstanding(ctx, tx)
}

type userMemoryRowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadUserUnderstanding(ctx context.Context, tx userMemoryRowReader, id string) (UserUnderstanding, error) {
	var u UserUnderstanding
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT data FROM user_understandings WHERE id=?", id).Scan(&raw); err != nil {
		return u, err
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return u, err
	}
	return u, nil
}

func loadUserRevision(ctx context.Context, tx *sql.Tx, id string, revision int) (UserUnderstanding, error) {
	u, err := loadUserUnderstanding(ctx, tx, id)
	if err != nil {
		return u, err
	}
	if u.Revision != revision {
		return u, ErrUserMemoryConflict
	}
	return u, nil
}

func blockMemorySources(ctx context.Context, tx *sql.Tx, ids []string) error {
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "INSERT INTO user_memory_blocked_sources VALUES(?) ON CONFLICT DO NOTHING", id); err != nil {
			return err
		}
	}
	return forgetMemoryCorrectionLinks(ctx, tx, ids)
}

// 撤回推断时留下当时的出处，仅供重读相关材料时找到纠正原因。
func evidenceLeaves(u UserUnderstanding, index map[string]UserUnderstanding) []string {
	var leaves []string
	seen := map[string]bool{}
	var collect func(UserUnderstanding)
	collect = func(node UserUnderstanding) {
		if seen[node.ID] {
			return
		}
		seen[node.ID] = true
		if len(node.SourceIDs)+len(node.BasedOn) == 0 {
			// 个人中心的自述没有聊天出处，详情读取和遗忘都使用条目本身的 ID。
			leaves = append(leaves, node.ID)
		}
		leaves = append(leaves, node.SourceIDs...)
		for _, id := range node.BasedOn {
			if base, ok := index[id]; ok {
				collect(base)
			}
		}
	}
	collect(u)
	slices.Sort(leaves)
	return slices.Compact(leaves)
}

// 用户或模型移走一条判断时，其他条目的正文与去留由整理者决定。
// 把直接引用接回原来的出处，详情仍可打开，也不会因删除一个私有依据而扩大阅读范围。
func removeUnderstanding(ctx context.Context, tx *sql.Tx, id string) error {
	old, err := loadUserUnderstanding(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // 也可能是只剩纠正记录的旧编号。
	}
	if err != nil {
		return err
	}
	children, err := memoryRows[UserUnderstanding](ctx, tx, `SELECT data FROM user_understandings
 WHERE ? IN (SELECT value FROM json_each(data,'$.based_on'))`, id)
	if err != nil {
		return err
	}
	for _, child := range children {
		child.BasedOn = slices.DeleteFunc(child.BasedOn, func(base string) bool { return base == id })
		child.BasedOn = uniqueMemoryIDs(append(child.BasedOn, old.BasedOn...))
		child.SourceIDs = uniqueMemoryIDs(append(child.SourceIDs, old.SourceIDs...))
		child.OwnerOnly = child.OwnerOnly || old.OwnerOnly
		child.Revision++
		if err := saveUnderstanding(ctx, tx, child); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM user_understandings WHERE id=?", id)
	return err
}

// 只在撤回读取权时更新 SQL 回执的标记。普通增补或订正不会让旧查询作废。
func markMemoryWithdrawal(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "UPDATE user_memory_epoch SET withdrawals=withdrawals+1 WHERE singleton=1")
	return err
}

func (s *Store) EditUserUnderstanding(ctx context.Context, id string, revision int, body string, shared bool, when UserUnderstandingTiming) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u, err := loadUserRevision(ctx, tx, id, revision)
	if err != nil {
		return err
	}
	body = strings.TrimSpace(body)
	if err = validateUnderstanding(body, when); err != nil {
		return err
	}
	bodyChanged := body != u.Body
	contentChanged := bodyChanged || when.TimeScope != u.TimeScope || when.ValidUntil != u.ValidUntil
	if !contentChanged && shared == u.Shared {
		return nil
	}
	if contentChanged {
		if err = queueUserMemoryEvent(ctx, tx, id, "updated", "user"); err != nil {
			return err
		}
		// 修订旧事或期限，原话和发生时间仍是这件事的出处。依赖关系留给
		// 下次整理时结合本人的修正复查。旧聊天回填须以本次编辑时间判断先后。
		u = userUnderstandingAt(u, time.Now())
		u.CorrectedAt = now()
		u.Reason = "本人修正时间范围"
		if bodyChanged {
			u.Body, u.Reason = body, "本人修正历史记述"
			if !u.Historical {
				u.Kind, u.Reason, u.ObservedAt = "stated", "本人修正", u.CorrectedAt
				u.RequestedIn = ""
			}
		}
		u.OwnerOnly = true
		u.TimeScope, u.ValidUntil = when.TimeScope, when.ValidUntil
		u = userUnderstandingAt(u, time.Now())
	}
	if u.Shared && !shared {
		if err := markMemoryWithdrawal(ctx, tx); err != nil {
			return err
		}
	}
	u.Revision++
	u.Shared = shared
	if err := saveUnderstanding(ctx, tx, u); err != nil {
		return err
	}
	return commitUnderstanding(ctx, tx)
}

func (s *Store) ForgetUserUnderstanding(ctx context.Context, id string, revision int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := loadUserRevision(ctx, tx, id, revision); err != nil {
		return err
	}
	if err = queueUserMemoryEvent(ctx, tx, id, "deleted", "user"); err != nil {
		return err
	}
	if err := forgetMemoryCorrectionLinks(ctx, tx, []string{id}); err != nil {
		return err
	}
	if err := markMemoryWithdrawal(ctx, tx); err != nil {
		return err
	}
	if err := removeUnderstanding(ctx, tx, id); err != nil {
		return err
	}
	return commitUnderstanding(ctx, tx)
}

// 消息与条目可一起增减。先汇集旧出处和合并项，再按编号移除失效的部分。
func updateEvidence(old, supplied, remove []string) ([]string, bool) {
	ids := uniqueMemoryIDs(append(slices.Clone(old), supplied...))
	kept := slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(remove, id) })
	return kept, len(kept) < len(ids)
}

// 只写模型交回的差异。补证沿用原判断；改变这一条的正文或范围时，原来的分享只适用于旧内容。
func (c UserMemoryChange) applyTo(old UserUnderstanding) UserUnderstanding {
	u := userUnderstandingAt(old, time.Now())
	u.ID, u.Revision = c.ID, old.Revision+1

	var removedSources, removedBases bool
	u.SourceIDs, removedSources = updateEvidence(old.SourceIDs, c.SourceIDs, c.RemoveSourceIDs)
	u.BasedOn, removedBases = updateEvidence(old.BasedOn, c.BasedOn, c.RemoveSourceIDs)
	if (removedSources || removedBases) && !u.Historical {
		u.ObservedAt = "" // 下面沿最终依据重新计算，不沿用已移走的消息时间。
	}
	if c.Action == "archive" {
		u.Historical, u.Shared, u.Reason = true, false, c.Reason
		u.ExpiredByDate = false
		return u
	}
	if c.Body != "" {
		u.Body = strings.TrimSpace(c.Body)
	}
	if c.Kind != "" {
		u.Kind = c.Kind
	}
	if c.RequestMessageID != "" {
		u.RequestedIn = c.RequestMessageID
	}
	if c.Kind != "" && c.Kind != "requested" {
		u.RequestedIn = ""
	}
	if c.ValidUntil != nil {
		u.ValidUntil = *c.ValidUntil
		if u.ExpiredByDate {
			u = userUnderstandingAt(u, time.Now())
		}
	}
	if u.RequestedIn != "" && !slices.Contains(u.SourceIDs, u.RequestedIn) {
		u.RequestedIn = ""
	}
	same := old.ID != "" && !removedSources && !removedBases && u.Body == old.Body && u.Kind == old.Kind &&
		u.ValidUntil == old.ValidUntil
	u.Shared = old.Shared && same
	if c.Reason != "" || !same {
		u.Reason = c.Reason
	}
	return u
}

// 一次 remember 的改动一起写入。只检查本轮档案版本，工具调用之间不占用写锁。
func (s *Store) writeReviewedChanges(ctx context.Context, tx *sql.Tx, epoch int64, changes []UserMemoryChange) error {
	result, err := tx.ExecContext(ctx, "UPDATE user_memory_epoch SET epoch=epoch+1 WHERE epoch=?", epoch)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return ErrUserMemoryConflict
	}
	entries, err := loadUnderstandings(ctx, tx)
	if err != nil {
		return err
	}
	if err := resolveMemorySources(changes, understandingIndex(entries)); err != nil {
		return fmt.Errorf("%w：%v", ErrInvalidUserUnderstanding, err)
	}
	return s.applyUnderstandingChanges(ctx, tx, changes, entries)
}

// 整理完成时才确认本轮消息与待复查事件。
func (s *Store) ApplyUserMemory(ctx context.Context, snapshot UserMemorySnapshot, through map[string]int64, changes []UserMemoryChange) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(changes) > 0 {
		if err = s.writeReviewedChanges(ctx, tx, snapshot.Epoch, changes); err != nil {
			return err
		}
	}
	// 即使本轮没有写入，也只确认快照内实际交付的消息与事件。
	now := time.Now().UnixNano()
	for room, end := range through {
		start := snapshot.Cursors[room]
		var current int64
		var reached bool
		if err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT through_seq FROM user_memory_cursors WHERE room_id=?),0),
        EXISTS(SELECT 1 FROM messages WHERE conversation_id=? AND seq=?)`, room, room, end).Scan(&current, &reached); err != nil {
			return err
		}
		if current != start {
			return ErrUserMemoryConflict
		}
		if !reached || end <= start || end > snapshot.ThroughSeq {
			return fmt.Errorf("%w：整理位置不是该聊天中的新消息", ErrInvalidUserUnderstanding)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO user_memory_cursors(room_id,through_seq,last_reviewed_at) VALUES(?,?,?) ON CONFLICT(room_id) DO UPDATE SET through_seq=excluded.through_seq,last_reviewed_at=excluded.last_reviewed_at`, room, end, now); err != nil {
			return err
		}
	}
	if snapshot.PendingThrough > 0 {
		result, err := tx.ExecContext(ctx, "DELETE FROM user_memory_pending WHERE seq<=?", snapshot.PendingThrough)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != int64(len(snapshot.Pending)) {
			return ErrUserMemoryConflict
		}
	}
	return tx.Commit()
}

func (s *Store) applyUnderstandingChanges(ctx context.Context, tx *sql.Tx, changes []UserMemoryChange, entries []UserUnderstanding) error {
	index := understandingIndex(entries)
	// 先确认要处理的已有条目。新增条目由程序分配实际编号。
	touched := map[string]bool{}

	for i, c := range changes {
		if c.Action == "upsert" && c.ID == "" {
			changes[i].ID = s.ids.New("understanding")
			continue
		}
		if c.Action == "forget" && c.ID == "" {
			continue
		}
		_, exists := index[c.ID]
		if !exists && c.Action == "forget" {
			continue
		} // 当场已遗忘，或仅剩后台纠正记录。
		if !exists || touched[c.ID] {
			return fmt.Errorf("%w：找不到或重复修改同一条目 %s", ErrInvalidUserUnderstanding, c.ID)
		}
		touched[c.ID] = true
	}

	merged, err := prepareMemoryMerges(changes, index, touched)
	if err != nil {
		return err
	}
	writes := map[string]UserUnderstanding{}
	var removals []string
	withdrew := false
	// 纠正和撤回同批提交。先登记纠正，让同批明确遗忘其依据也能清走记录，无关先后顺序。
	for _, c := range changes {
		if c.Action == "retire" {
			if err := saveMemoryCorrection(ctx, tx, index[c.ID], c, index); err != nil {
				return err
			}
		}
	}
	for _, c := range changes {
		old := index[c.ID]
		switch c.Action {
		case "upsert", "archive":
			u := c.applyTo(old)
			if c.Action == "upsert" {
				if err := validateUnderstanding(u.Body, UserUnderstandingTiming{u.TimeScope, u.ValidUntil}); err != nil {
					return err
				}
				if u.Kind == "requested" && u.RequestedIn == "" {
					return fmt.Errorf("%w：requested 需要在 source_ids 首项提供本人提出要求的消息 ID", ErrInvalidUserUnderstanding)
				}
				if u.Kind != "requested" && u.Kind != "stated" && u.Kind != "inferred" || (len(u.SourceIDs)+len(u.BasedOn) == 0 && !u.OwnerOnly) {
					return fmt.Errorf("%w：条目需有依据并区分本人要求、自述与推断", ErrInvalidUserUnderstanding)
				}
			}
			writes[c.ID] = u
		case "forget":
			withdrew = true
			// 提出遗忘的消息也可能同时交代新内容。只撤出明确列出的旧消息，不裁剪原话。
			var author string
			err := tx.QueryRowContext(ctx, "SELECT author_id FROM messages WHERE id=?", c.RequestMessageID).Scan(&author)
			if errors.Is(err, sql.ErrNoRows) || err == nil && author != "user" {
				return fmt.Errorf("%w：forget 的 source_ids 首项必须指向真人消息", ErrInvalidUserUnderstanding)
			}
			if err != nil {
				return err
			}
			sources := slices.DeleteFunc(slices.Clone(c.SourceIDs), func(id string) bool { return id == c.RequestMessageID })
			if c.ID == "" && len(sources) == 0 {
				return fmt.Errorf("%w：遗忘缺少对象", ErrInvalidUserUnderstanding)
			}
			if err := blockMemorySources(ctx, tx, sources); err != nil {
				return err
			}
			if c.ID == "" {
				continue
			}
			if err := forgetMemoryCorrectionLinks(ctx, tx, []string{c.ID}); err != nil {
				return err
			}
			removals = append(removals, c.ID)
		case "retire":
			removals = append(removals, c.ID)
		default:
			return fmt.Errorf("%w：未知更新方式 %q", ErrInvalidUserUnderstanding, c.Action)
		}
	}
	next := understandingIndex(entries)
	for id, u := range writes {
		next[id] = u
	}

	redirectMemoryMerges(next, writes, merged)

	// 直接来源必须真实存在，绝不把后台整理时间充当本人确认时间。间接判断
	// 沿着已有依据计算时间，并检查引用的依据存在且没有成环。
	resolving := map[string]bool{}
	resolved := map[string]bool{}
	var resolve func(string) (string, error)
	resolve = func(id string) (string, error) {
		u, ok := next[id]
		if !ok || resolving[id] {
			return "", fmt.Errorf("%w：条目依据已撤回或形成循环：%s", ErrInvalidUserUnderstanding, id)
		}
		if resolved[id] {
			return u.ObservedAt, nil
		}
		resolving[id] = true
		// 即使中间条目未改写，也沿最终引用检查一遍。否则给一项理解
		// 追加它自己的下游判断作为依据时，原有的循环检查会在中途停下。
		for _, base := range u.BasedOn {
			if _, err := resolve(base); err != nil {
				return "", err
			}
		}
		delete(resolving, id)
		resolved[id] = true
		if _, writing := writes[id]; !writing {
			return u.ObservedAt, nil
		}
		var observed time.Time
		observe := func(stamp string) {
			if at, e := time.Parse(time.RFC3339, stamp); e == nil && at.After(observed) {
				observed = at
			}
		}
		if u.OwnerOnly {
			observe(u.ObservedAt)
		}
		for _, source := range u.SourceIDs {
			var author, stamp string
			var blocked bool
			err := tx.QueryRowContext(ctx, `SELECT m.author_id,m.created_at,EXISTS(SELECT 1 FROM user_memory_blocked_sources b WHERE b.message_id=m.id) FROM messages m WHERE m.id=?`, source).Scan(&author, &stamp, &blocked)
			// 别的独立条目可能与已遗忘内容引用了同一条消息。旧条目仍可保留
			// 自己原有的来源号；封存的原话不能再作为另一个新条目的依据。
			if errors.Is(err, sql.ErrNoRows) || blocked && !slices.Contains(index[id].SourceIDs, source) {
				return "", fmt.Errorf("%w：消息依据已撤回或不存在：%s", ErrInvalidUserUnderstanding, source)
			}
			if err != nil {
				return "", err
			}
			// 是否提出了要求由模型结合语境判断。程序只核对所指消息确由本人发出。
			if source == u.RequestedIn && author != "user" {
				return "", fmt.Errorf("%w：requested 的 source_ids 首项必须指向真人消息", ErrInvalidUserUnderstanding)
			}
			if author == "user" {
				observe(stamp)
			}
		}
		for _, base := range u.BasedOn {
			observe(next[base].ObservedAt)
		}
		if !u.Historical && !observed.IsZero() {
			u.ObservedAt = observed.UTC().Format(time.RFC3339Nano)
		}
		next[id] = u
		return u.ObservedAt, nil
	}
	for id := range writes {
		if _, err := resolve(id); err != nil {
			return err
		}
	}
	// 保留新建条目的提交顺序，随后写回仅因引用转移而变化的条目。
	for _, c := range changes {
		if _, ok := writes[c.ID]; !ok {
			continue
		}
		if err := saveUnderstanding(ctx, tx, next[c.ID]); err != nil {
			return err
		}
		delete(writes, c.ID)
	}
	for id := range writes {
		if err := saveUnderstanding(ctx, tx, next[id]); err != nil {
			return err
		}
	}
	for id := range merged {
		if _, err := tx.ExecContext(ctx, "DELETE FROM user_understandings WHERE id=?", id); err != nil {
			return err
		}
	}
	// 所有改写先按模型给出的最终关系落地。再移走它指名的条目；独立判断不级联删除。
	for _, id := range removals {
		if err := removeUnderstanding(ctx, tx, id); err != nil {
			return err
		}
	}
	if withdrew {
		return markMemoryWithdrawal(ctx, tx)
	}
	return nil
}
