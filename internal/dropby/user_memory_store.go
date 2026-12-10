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

// 真人是这一份档案的所有者。成员自己整理的经历仍由 memories 保存。
// SourceIDs 是直接依据，BasedOn 保留推断所依赖的独立判断；两者都能影响可见对象。
type UserUnderstanding struct {
	Cues          []string `json:"cues,omitempty"` // 正文中适合再次接起这件事的具体名字。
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
	Cursor           int64
	Entries          []UserUnderstanding
	BlockedSourceIDs []string
	Corrections      []storedMemoryCorrection
}

type UserMemoryChange struct {
	Cues               []string `json:"cues,omitempty"`
	LocalID            string   `json:"local_id,omitempty"` // 本批新增条目之间可互相引用，写入前换成真实记录号。
	Action             string   `json:"action"`
	ID                 string   `json:"id,omitempty"`
	Body               string   `json:"body,omitempty"`
	Kind               string   `json:"kind,omitempty"`
	SourceIDs          []string `json:"source_ids,omitempty"`
	BasedOn            []string `json:"based_on,omitempty"`
	TimeScope          *string  `json:"time_scope,omitempty"`
	ValidUntil         *string  `json:"valid_until,omitempty"`
	Reason             string   `json:"reason,omitempty"`
	ReplaceEvidence    bool     `json:"replace_evidence,omitempty"`
	ForgetRequestID    string   `json:"forget_request_id,omitempty"`
	ForgetRequestQuote string   `json:"forget_request_quote,omitempty"`
}

func (s *Store) initUserUnderstanding() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS user_understandings(id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS user_memory_epoch(singleton INTEGER PRIMARY KEY CHECK(singleton=1), epoch INTEGER NOT NULL);
INSERT OR IGNORE INTO user_memory_epoch VALUES(1,0);
CREATE TABLE IF NOT EXISTS user_memory_cursors(room_id TEXT PRIMARY KEY REFERENCES conversations(id), through_seq INTEGER NOT NULL, last_reviewed_at INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS user_memory_blocked_sources(message_id TEXT PRIMARY KEY REFERENCES messages(id));
CREATE TABLE IF NOT EXISTS user_memory_source_excerpts(message_id TEXT PRIMARY KEY REFERENCES messages(id), body TEXT NOT NULL);
CREATE VIEW IF NOT EXISTS user_memory_messages AS
 SELECT m.seq,m.id,m.conversation_id,m.author_id,coalesce(e.body,m.body) AS body,
 m.reply_to,m.mentions,m.evidence,m.notify,m.created_at
 FROM messages m LEFT JOIN user_memory_source_excerpts e ON e.message_id=m.id;
CREATE TABLE IF NOT EXISTS user_memory_review_failures(room_id TEXT PRIMARY KEY, attempts INTEGER NOT NULL, next_attempt_at INTEGER NOT NULL, failure TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS user_memory_withdrawn_basis(basis TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS user_memory_corrections(id TEXT PRIMARY KEY, data TEXT NOT NULL);
`)
	if err != nil {
		return err
	}
	var hasReviewTime bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('user_memory_cursors') WHERE name='last_reviewed_at')").Scan(&hasReviewTime); err != nil {
		return err
	}
	if !hasReviewTime {
		if _, err := s.db.Exec("ALTER TABLE user_memory_cursors ADD COLUMN last_reviewed_at INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	return nil
}

func userUnderstandingAt(u UserUnderstanding, asOf time.Time) UserUnderstanding {
	// 明确结束的旧事（包括旧版未区分原因的历史记录）保持归档。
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
		for i, u := range entries {
			entries[i] = userUnderstandingAt(u, asOf)
		}
		return entries, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT j.value,m.conversation_id FROM user_understandings u,
		json_each(u.data,'$.source_ids') j JOIN messages m ON m.id=j.value
		JOIN participants p ON p.conversation_id=m.conversation_id WHERE p.member_id=?`, memberID)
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
		known[u.ID] = false // 兼容损坏的旧库，不沿循环放大可见性。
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
			u.SourceIDs, u.BasedOn, u.Reason, u.CorrectedAt = nil, nil, "", ""
		} else if room != "" && !inRoom[u.ID] {
			continue
		}
		result = append(result, userUnderstandingAt(u, asOf))
	}
	return result, nil
}

func memoryPosition(ctx context.Context, tx *sql.Tx, room string) (epoch, cursor int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT epoch,COALESCE((SELECT through_seq FROM user_memory_cursors WHERE room_id=?),0) FROM user_memory_epoch`, room).Scan(&epoch, &cursor)
	return
}

func (s *Store) UserMemorySnapshot(ctx context.Context, room string) (UserMemorySnapshot, error) {
	var snapshot UserMemorySnapshot
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return snapshot, err
	}
	defer tx.Rollback()
	snapshot.Epoch, snapshot.Cursor, err = memoryPosition(ctx, tx, room)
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

func (s *Store) AddUserUnderstanding(ctx context.Context, body string, shared bool, timing ...UserUnderstandingTiming) (UserUnderstanding, error) {
	var when UserUnderstandingTiming
	if len(timing) > 0 {
		when = timing[0]
	}
	if err := validateUnderstanding(body, when); err != nil {
		return UserUnderstanding{}, err
	}
	u := UserUnderstanding{ID: newID("understanding"), Body: strings.TrimSpace(body), Kind: "stated", OwnerOnly: true, Shared: shared, Revision: 1, ObservedAt: now(), TimeScope: when.TimeScope, ValidUntil: when.ValidUntil, Reason: "本人主动告知"}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return UserUnderstanding{}, err
	}
	defer tx.Rollback()
	if err = saveUnderstanding(ctx, tx, u); err != nil {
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

// 用递归的依赖关系找到受影响的判断。具体领域互相独立时，撤回一个依据
// 不会误删另一个领域的条目。批量整理中已重新核对的推断可以随同一笔事务写回。
func dependentUnderstandings(ctx context.Context, tx *sql.Tx, id string) ([]UserUnderstanding, error) {
	return memoryRows[UserUnderstanding](ctx, tx, `WITH RECURSIVE descendants(id) AS (
		SELECT ? UNION SELECT u.id FROM descendants d JOIN user_understandings u
		JOIN json_each(u.data,'$.based_on') b ON b.value=d.id)
		SELECT u.data FROM descendants d JOIN user_understandings u ON u.id=d.id`, id)
}

func blockMemorySources(ctx context.Context, tx *sql.Tx, ids []string) error {
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "INSERT INTO user_memory_blocked_sources VALUES(?) ON CONFLICT DO NOTHING", id); err != nil {
			return err
		}
	}
	return forgetMemoryCorrectionLinks(ctx, tx, ids)
}

// 把模型从真人原话中摘出的遗忘请求从记忆依据里拿掉，原聊天不变。同一句
// 可以撤回多条记忆，所有引文都按同一份原文定位，重叠部分只移除一次。
func omitForgetQuotes(ctx context.Context, tx *sql.Tx, requests map[string][]string) error {
	for id, quotes := range requests {
		var body string
		if err := tx.QueryRowContext(ctx, "SELECT body FROM user_memory_messages WHERE id=?", id).Scan(&body); err != nil {
			return err
		}
		var spans [][2]int
		for _, quote := range quotes {
			start := strings.Index(body, quote)
			if start < 0 {
				return ErrUserMemoryConflict
			}
			spans = append(spans, [2]int{start, start + len(quote)})
		}
		slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
		var parts []string
		end := 0
		for _, span := range spans {
			if end < span[0] {
				parts = append(parts, body[end:span[0]])
			}
			end = max(end, span[1])
		}
		parts = append(parts, body[end:])
		excerpt := strings.TrimSpace(strings.Join(parts, "\n"))
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_memory_source_excerpts(message_id,body) VALUES(?,?)
			ON CONFLICT(message_id) DO UPDATE SET body=excluded.body`, id, excerpt); err != nil {
			return err
		}
	}
	return nil
}

// 以真正的原始依据标识已撤回的组合。以后增加新证据可以重新考虑；
// 切换 source_ids 和 based_on 的写法或调换次序，不能洗掉一次遗忘。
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
			leaves = append(leaves, node.ID+"/"+node.ObservedAt)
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

// 本人要求遗忘时，独立的下层观察仍然成立，封存的是这个判断当时使用的证据组合。
func forgetUnderstandingEvidence(ctx context.Context, tx *sql.Tx, id string, sources, basis []string) error {
	if err := forgetMemoryCorrectionLinks(ctx, tx, []string{id}); err != nil {
		return err
	}
	if err := blockMemorySources(ctx, tx, sources); err != nil {
		return err
	}
	if len(basis) > 0 {
		_, err := tx.ExecContext(ctx, `INSERT INTO user_memory_withdrawn_basis VALUES(?) ON CONFLICT DO NOTHING`, asJSON(basis))
		return err
	}
	return nil
}

func withdrawUnderstanding(ctx context.Context, tx *sql.Tx, u UserUnderstanding, block bool, index map[string]UserUnderstanding) error {
	if block {
		var basis []string
		if len(u.BasedOn) > 0 {
			basis = evidenceLeaves(u, index)
		}
		if err := forgetUnderstandingEvidence(ctx, tx, u.ID, u.SourceIDs, basis); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM user_understandings WHERE id=?", u.ID)
	return err
}

func forgetUnderstandingTree(ctx context.Context, tx *sql.Tx, id string) error {
	affected, err := dependentUnderstandings(ctx, tx, id)
	if err != nil {
		return err
	}
	entries, err := loadUnderstandings(ctx, tx)
	if err != nil {
		return err
	}
	index := understandingIndex(entries)
	for _, item := range affected {
		if err := withdrawUnderstanding(ctx, tx, item, true, index); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) EditUserUnderstanding(ctx context.Context, id string, revision int, body string, shared bool, timing ...UserUnderstandingTiming) error {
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
	when := UserUnderstandingTiming{u.TimeScope, u.ValidUntil}
	if len(timing) > 0 {
		when = timing[0]
	}
	if err = validateUnderstanding(body, when); err != nil {
		return err
	}
	bodyChanged := body != u.Body
	contentChanged := bodyChanged || when.TimeScope != u.TimeScope || when.ValidUntil != u.ValidUntil
	if !contentChanged && shared == u.Shared {
		return nil
	}
	if contentChanged {
		// 修订旧事或期限，原话和发生时间仍是这件事的出处。依赖关系留给
		// 下次整理时结合本人的修正复查。旧聊天回填须以本次编辑时间判断先后。
		u = userUnderstandingAt(u, time.Now())
		u.CorrectedAt = now()
		u.Reason = "本人修正时间范围"
		if bodyChanged {
			u.Body, u.Reason = body, "本人修正历史记述"
			u.Cues = understandingCues(body, u.Cues)
			if !u.Historical {
				// 本人改写当前事实仍走原有的纠正流程，防止旧依据重新覆盖本人告知。
				if err := forgetUnderstandingTree(ctx, tx, id); err != nil {
					return err
				}
				u.Kind, u.Reason = "stated", "本人修正"
				u.SourceIDs, u.BasedOn, u.ObservedAt = nil, nil, u.CorrectedAt
			}
		}
		u.OwnerOnly = true
		u.TimeScope, u.ValidUntil = when.TimeScope, when.ValidUntil
		u = userUnderstandingAt(u, time.Now())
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
	if err := forgetUnderstandingTree(ctx, tx, id); err != nil {
		return err
	}
	return commitUnderstanding(ctx, tx)
}

func understandingCues(body string, cues []string) []string {
	var kept []string
	for _, cue := range cues {
		cue = strings.TrimSpace(cue)
		if cue != "" && strings.Contains(body, cue) && !slices.Contains(kept, cue) {
			kept = append(kept, cue)
		}
	}
	return kept
}

func updateEvidence(old, supplied []string, replace bool) (ids []string, removed bool) {
	if supplied == nil {
		return old, false
	}
	if replace {
		ids = uniqueMemoryIDs(supplied)
		return ids, slices.ContainsFunc(old, func(id string) bool { return !slices.Contains(ids, id) })
	}
	return uniqueMemoryIDs(append(slices.Clone(old), supplied...)), false
}

// 普通整理只写模型交回的差异。补充证据沿用原判断；明确换依据、改结论
// 或改变适用范围时，相关推断与分享仍按原有修订流程重新计算。
func (c UserMemoryChange) applyTo(old UserUnderstanding) (UserUnderstanding, bool) {
	u := userUnderstandingAt(old, time.Now())
	u.ID, u.Revision = c.ID, old.Revision+1
	replace := c.Action == "upsert" && c.ReplaceEvidence
	var removedSources, removedBases bool
	u.SourceIDs, removedSources = updateEvidence(old.SourceIDs, c.SourceIDs, replace)
	u.BasedOn, removedBases = updateEvidence(old.BasedOn, c.BasedOn, replace)
	if (removedSources || removedBases) && !u.Historical {
		u.ObservedAt = "" // 下面沿最终依据重新计算，不沿用已移走的消息时间。
	}
	if c.Action == "archive" {
		u.Historical, u.Shared, u.Reason = true, false, c.Reason
		u.ExpiredByDate = false
		return u, false
	}
	if c.Body != "" {
		u.Body = strings.TrimSpace(c.Body)
	}
	if c.Kind != "" {
		u.Kind = c.Kind
	}
	if c.TimeScope != nil {
		u.TimeScope = *c.TimeScope
	}
	if c.ValidUntil != nil {
		u.ValidUntil = *c.ValidUntil
		if u.ExpiredByDate {
			u = userUnderstandingAt(u, time.Now())
		}
	}
	if c.Cues != nil {
		u.Cues = c.Cues
	}
	u.Cues = understandingCues(u.Body, u.Cues)
	same := old.ID != "" && !removedSources && !removedBases && u.Body == old.Body && u.Kind == old.Kind &&
		u.ValidUntil == old.ValidUntil && u.TimeScope == old.TimeScope
	u.Shared = old.Shared && same
	if c.Reason != "" || !same {
		u.Reason = c.Reason
	}
	return u, same
}

// ApplyUserMemory 在网络请求以外取得快照，在一个短事务里校验整份档案的
// 版本及本房间游标。其他房间或真人在推理期间有修改时，旧结果不能覆盖它。
func (s *Store) ApplyUserMemory(ctx context.Context, room string, snapshot UserMemorySnapshot, through int64, changes []UserMemoryChange) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	epoch, cursor, err := memoryPosition(ctx, tx, room)
	if err != nil {
		return err
	}
	if epoch != snapshot.Epoch || cursor != snapshot.Cursor {
		return ErrUserMemoryConflict
	}
	var reached bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM messages WHERE conversation_id=? AND seq=?)", room, through).Scan(&reached); err != nil {
		return err
	}
	if !reached || through <= cursor {
		return fmt.Errorf("%w：整理位置不是该聊天中的新消息", ErrInvalidUserUnderstanding)
	}
	if len(changes) > 0 {
		if err := s.applyUnderstandingChanges(ctx, tx, changes); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE user_memory_epoch SET epoch=epoch+1"); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO user_memory_cursors(room_id,through_seq,last_reviewed_at) VALUES(?,?,?) ON CONFLICT(room_id) DO UPDATE SET through_seq=excluded.through_seq, last_reviewed_at=excluded.last_reviewed_at`, room, through, time.Now().UnixNano()); err != nil {
		return err
	}
	return tx.Commit()
}

// 升级后开始整理的旧私聊可能比用户昨天亲自纠正的档案早好几个月。新旧依据
// 按人实际说话的时刻比较，后台任务启动更晚不足以推翻那次明确告知。
func hasEvidenceAfter(ctx context.Context, tx *sql.Tx, c UserMemoryChange, index map[string]UserUnderstanding, old UserUnderstanding) (bool, error) {
	cutoff, err := time.Parse(time.RFC3339, firstValue(old.ObservedAt, old.CorrectedAt))
	if err != nil {
		return false, err
	}
	if edited, err := time.Parse(time.RFC3339, old.CorrectedAt); err == nil && edited.After(cutoff) {
		cutoff = edited
	}
	for _, id := range c.BasedOn {
		base := index[id]
		for _, stamp := range []string{base.ObservedAt, base.CorrectedAt} {
			if at, err := time.Parse(time.RFC3339, stamp); err == nil && at.After(cutoff) {
				return true, nil
			}
		}
	}
	sources := c.SourceIDs
	if c.Action == "forget" && c.ForgetRequestID != "" {
		sources = append(slices.Clone(sources), c.ForgetRequestID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.created_at FROM json_each(?) j JOIN messages m ON m.id=j.value WHERE m.author_id='user'`, asJSON(sources))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return false, err
		}
		if at, e := time.Parse(time.RFC3339, value); e == nil && at.After(cutoff) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) applyUnderstandingChanges(ctx context.Context, tx *sql.Tx, changes []UserMemoryChange) error {
	entries, err := loadUnderstandings(ctx, tx)
	if err != nil {
		return err
	}
	index := understandingIndex(entries)
	fresh := make([]UserMemoryChange, 0, len(changes))
	for _, c := range changes {
		old := index[c.ID]
		if old.OwnerOnly && (old.ObservedAt != "" || old.CorrectedAt != "") {
			newer, err := hasEvidenceAfter(ctx, tx, c, index, old)
			if err != nil {
				return err
			}
			if !newer {
				continue
			}
		}
		fresh = append(fresh, c)
	}
	changes = fresh
	// 先确认目标并分配新编号。同批条目可以前后互引，旧判断也可以在
	// 原依据失效的同一批，用模型明确选定的新依据重新建立。
	localIDs := map[string]string{}
	touched := map[string]bool{}
	forgottenCorrections := map[string]storedMemoryCorrection{}
	for i, c := range changes {
		if c.Action == "upsert" && c.ID == "" {
			changes[i].ID = newID("understanding")
			if c.LocalID != "" {
				if _, exists := index[c.LocalID]; exists || localIDs[c.LocalID] != "" {
					return fmt.Errorf("%w：本批临时编号重复 %s", ErrInvalidUserUnderstanding, c.LocalID)
				}
				localIDs[c.LocalID] = changes[i].ID
			}
			continue
		}
		if c.Action == "forget" && c.ID == "" {
			continue
		}
		_, exists := index[c.ID]
		if !exists && c.Action == "forget" {
			// 旧判断已退出档案，用户也可以指名遗忘它的纠正记录。
			rows, err := memoryRows[storedMemoryCorrection](ctx, tx, "SELECT data FROM user_memory_corrections WHERE id=?", c.ID)
			if err != nil {
				return err
			}
			if len(rows) != 0 {
				forgottenCorrections[c.ID] = rows[0]
				exists = true
			}
		}
		if !exists || touched[c.ID] {
			return fmt.Errorf("%w：找不到或重复修改同一条目 %s", ErrInvalidUserUnderstanding, c.ID)
		}
		touched[c.ID] = true
	}

	writes := map[string]UserUnderstanding{}
	affected := map[string]bool{} // 只有明确遗忘才封存旧证据。
	requestQuotes := map[string][]string{}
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
			c.BasedOn = slices.Clone(c.BasedOn)
			for j, id := range c.BasedOn {
				if realID, ok := localIDs[id]; ok {
					c.BasedOn[j] = realID
				}
			}
			u, same := c.applyTo(old)
			if c.Action == "upsert" {
				if err := validateUnderstanding(u.Body, UserUnderstandingTiming{u.TimeScope, u.ValidUntil}); err != nil {
					return err
				}
				if u.Kind != "stated" && u.Kind != "inferred" || len(u.SourceIDs)+len(u.BasedOn) == 0 {
					return fmt.Errorf("%w：条目需有依据并区分自述与推测", ErrInvalidUserUnderstanding)
				}
			}
			writes[c.ID] = u
			if old.ID == "" || same {
				continue
			}
		case "forget":
			if c.ForgetRequestID != "" {
				requestQuotes[c.ForgetRequestID] = append(requestQuotes[c.ForgetRequestID], c.ForgetRequestQuote)
			}
			if len(c.SourceIDs) == 0 && c.ID == "" && c.ForgetRequestID == "" {
				return fmt.Errorf("%w：遗忘缺少对象", ErrInvalidUserUnderstanding)
			}
			// 同一句既可以授权遗忘，也可以另述新事实。其正文按摘录处理，
			// 只有单独指明的其他旧依据才整条封存。
			sources := slices.DeleteFunc(slices.Clone(c.SourceIDs), func(id string) bool { return id == c.ForgetRequestID })
			if err := blockMemorySources(ctx, tx, sources); err != nil {
				return err
			}
			if c.ID == "" {
				continue
			}
			if note, ok := forgottenCorrections[c.ID]; ok {
				var basis []string
				if len(note.BasedOn) > 0 {
					basis = note.Evidence
				}
				if err := forgetUnderstandingEvidence(ctx, tx, note.ID, note.OriginalSources, basis); err != nil {
					return err
				}
				continue
			}
		case "retire":
		default:
			return fmt.Errorf("%w：未知更新方式 %q", ErrInvalidUserUnderstanding, c.Action)
		}
		children, err := dependentUnderstandings(ctx, tx, c.ID)
		if err != nil {
			return err
		}
		for _, child := range children {
			affected[child.ID] = affected[child.ID] || c.Action == "forget"
		}
	}
	if err := omitForgetQuotes(ctx, tx, requestQuotes); err != nil {
		return err
	}
	next := understandingIndex(entries)
	for id, block := range affected {
		if err := withdrawUnderstanding(ctx, tx, index[id], block, index); err != nil {
			return err
		}
		delete(next, id)
	}
	for _, c := range changes {
		u, writing := writes[c.ID]
		if !writing {
			continue
		}
		if forgotten, reconsidered := affected[c.ID]; reconsidered {
			if forgotten {
				return fmt.Errorf("%w：遗忘同一事件时不能重写它的衍生条目", ErrInvalidUserUnderstanding)
			}
			// 间接依据被换过时，重新写回的推断也只能采用本次理由。
			u.Shared, u.Reason = false, c.Reason
		}
		next[c.ID] = u
	}

	// 直接来源必须真实存在，绝不把后台整理时间充当本人确认时间。间接判断
	// 沿着已有依据计算时间，并检查每个依据仍存在、没有循环或重用遗忘的组合。
	resolving := map[string]bool{}
	resolved := map[string]bool{}
	suppressed := map[string]bool{}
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
			if suppressed[base] {
				suppressed[id] = true
			}
		}
		delete(resolving, id)
		resolved[id] = true
		if _, writing := writes[id]; !writing {
			return u.ObservedAt, nil
		}
		var observed time.Time
		statedEvidence := u.Historical && u.OwnerOnly && u.ObservedAt != ""
		observe := func(stamp string) {
			if at, e := time.Parse(time.RFC3339, stamp); e == nil && at.After(observed) {
				observed = at
			}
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
			if author == "user" {
				statedEvidence = true
				observe(stamp)
			}
		}
		for _, base := range u.BasedOn {
			parent := next[base]
			observe(parent.ObservedAt)
			if parent.Kind == "stated" && parent.ObservedAt != "" {
				statedEvidence = true
			}
		}
		if u.Kind == "stated" && !statedEvidence {
			return "", fmt.Errorf("%w：自述需要真人明确提供的依据", ErrInvalidUserUnderstanding)
		}
		// 这项旧推断被真人要求遗忘后，原先独立的下层证据可能都还有效。
		// 只丢弃用同一组合重新推出来的结论，让同批的其他新理解和游标正常提交。
		var withdrawn bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM user_memory_withdrawn_basis WHERE basis=?)", asJSON(evidenceLeaves(u, next))).Scan(&withdrawn); err != nil {
			return "", err
		}
		if withdrawn {
			suppressed[id] = true
		}
		if !u.Historical && !observed.IsZero() {
			u.ObservedAt = observed.UTC().Format(time.RFC3339Nano)
		}
		next[id] = u
		return u.ObservedAt, nil
	}
	for _, c := range changes {
		if c.Action != "upsert" && c.Action != "archive" {
			continue
		}
		if _, err := resolve(c.ID); err != nil {
			return err
		}
		if suppressed[c.ID] {
			continue
		}
		if err := saveUnderstanding(ctx, tx, next[c.ID]); err != nil {
			return err
		}
	}
	return nil
}
