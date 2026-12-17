package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"drop_by/internal/dropby/tools/artifact"
	"drop_by/internal/dropby/tools/whiteboard"
)

// 消息只带分享时的标识、版本和公开近况。正文按需打开，关注关系不会随消息发给同伴。
type boardQuote struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	Title   string `json:"title"`
	Phase   string `json:"phase"`
	Status  string `json:"status"`
}

var errBoardQuote = errors.New("请引用当前群里的白板")

func boardReferences(ids []string) []boardQuote {
	var quotes []boardQuote
	for _, id := range ids {
		quotes = append(quotes, boardQuote{ID: id})
	}
	return quotes
}

// 在消息事务中从原板取值，任何一张不属于目标群就一起回滚。以后改板不改写旧发言。
func insertBoardQuotes(tx *sql.Tx, m Message) error {
	for i := range m.Whiteboards {
		b := &m.Whiteboards[i]
		err := tx.QueryRow(`SELECT version,title,phase,status FROM board_versions WHERE conversation_id=? AND id=? ORDER BY version DESC LIMIT 1`, m.ConversationID, b.ID).Scan(&b.Version, &b.Title, &b.Phase, &b.Status)
		if errors.Is(err, sql.ErrNoRows) {
			return errBoardQuote
		}
		if err != nil {
			return err
		}
	}
	_, err := tx.Exec(`INSERT INTO message_board_quotes(message_id,quotes) VALUES(?,?)`, m.ID, asJSON(m.Whiteboards))
	return err
}

type boardRevision struct {
	Version int    `json:"version"`
	Editor  string `json:"editor_id"`
	Updated string `json:"updated_at"`
}

type boardView struct {
	boardRevision
	ID            string          `json:"id"`
	Room          string          `json:"conversation_id"`
	Title         string          `json:"title"`
	Phase         string          `json:"phase"`
	Status        string          `json:"status"`
	Content       string          `json:"content,omitempty"`
	Participants  []string        `json:"participants,omitempty"`
	Participating bool            `json:"participating,omitempty"`
	Following     bool            `json:"following,omitempty"`
	History       []boardRevision `json:"history,omitempty"`
}

// 每版保存当时完整的四项内容。参与和关注是个人的当前选择，不改动白板版本或更新时间。
func (s *Store) initBoards() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS board_versions (
 id TEXT NOT NULL, conversation_id TEXT NOT NULL REFERENCES conversations(id), version INTEGER NOT NULL,
 title TEXT NOT NULL, phase TEXT NOT NULL, status TEXT NOT NULL, content TEXT NOT NULL,
 editor_id TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY(id,version));
 CREATE INDEX IF NOT EXISTS boards_room ON board_versions(conversation_id,id,version);
 CREATE TABLE IF NOT EXISTS board_relations (
 board_id TEXT NOT NULL, member_id TEXT NOT NULL, participating INTEGER NOT NULL, following INTEGER NOT NULL,
 PRIMARY KEY(board_id,member_id));
 CREATE TABLE IF NOT EXISTS message_board_quotes(
 message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE, quotes TEXT NOT NULL);`)
	return err
}

// 房间成员资格决定可见范围。历史版本沿用当前的访问范围，任何视图都只返回本人的关注。
func boardViews(tx *sql.Tx, actor, room string, a whiteboard.Args, scene bool) ([]boardView, error) {
	query := `SELECT b.id,b.conversation_id,b.version,b.editor_id,b.updated_at,b.title,b.phase,b.status,
 CASE WHEN ? AND (? OR me.participating) THEN b.content ELSE '' END,
 coalesce(me.participating,0),coalesce(me.following,0),
 (SELECT json_group_array(member_id) FROM board_relations WHERE board_id=b.id AND participating)
 FROM board_versions b LEFT JOIN board_relations me ON me.board_id=b.id AND me.member_id=?
 WHERE (?='user' OR b.conversation_id IN (SELECT conversation_id FROM participants WHERE member_id=?))`
	args := []any{a.Action != "list" && (!scene || room != ""), !scene, actor, actor, actor}
	if room != "" {
		query += " AND b.conversation_id=?"
		args = append(args, room)
	}
	if a.ID != "" {
		query += " AND b.id=?"
		args = append(args, a.ID)
	}
	if a.Action == "read" && a.Version != 0 {
		query += " AND b.version=?"
		args = append(args, a.Version)
	} else {
		query += " AND b.version=(SELECT max(version) FROM board_versions WHERE id=b.id)"
	}
	if scene {
		// 群内人人能发现活跃白板。到个人活动时只带本人参与或关注的跨群近况。
		query += " AND b.phase IN ('planning','in_progress')"
		if room == "" {
			query += " AND (me.participating OR me.following)"
		}
	}
	if a.Action == "list" {
		if a.Phase != nil {
			query += " AND b.phase=?"
			args = append(args, *a.Phase)
		}
		if a.Participating != nil {
			query += " AND coalesce(me.participating,0)=?"
			args = append(args, *a.Participating)
		}
		if a.Following != nil {
			query += " AND coalesce(me.following,0)=?"
			args = append(args, *a.Following)
		}
		if a.Query != "" {
			query += " AND instr(lower(b.title||char(10)||b.status||char(10)||b.content),lower(?))>0"
			args = append(args, a.Query)
		}
	}
	rows, err := tx.Query(query+" ORDER BY b.rowid DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	boards := []boardView{}
	for rows.Next() {
		var b boardView
		var people string
		if err := rows.Scan(&b.ID, &b.Room, &b.Version, &b.Editor, &b.Updated, &b.Title, &b.Phase, &b.Status, &b.Content, &b.Participating, &b.Following, &people); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(people), &b.Participants); err != nil {
			return nil, err
		}
		if scene && (!b.Participating || room == "") {
			b.Participants = nil
		}
		boards = append(boards, b)
	}
	return boards, rows.Err()
}

func openBoard(tx *sql.Tx, actor string, a whiteboard.Args) (boardView, error) {
	if a.ID == "" {
		return boardView{}, fmt.Errorf("请提供白板 ID")
	}
	list, err := boardViews(tx, actor, "", a, false)
	if err != nil {
		return boardView{}, err
	}
	if len(list) == 0 {
		return boardView{}, fmt.Errorf("找不到可见的白板或指定版本")
	}
	b := list[0]
	if a.History {
		rows, err := tx.Query("SELECT version,editor_id,updated_at FROM board_versions WHERE id=? ORDER BY version DESC", b.ID)
		if err != nil {
			return b, err
		}
		defer rows.Close()
		for rows.Next() {
			var r boardRevision
			if err := rows.Scan(&r.Version, &r.Editor, &r.Updated); err != nil {
				return b, err
			}
			b.History = append(b.History, r)
		}
		if err := rows.Err(); err != nil {
			return b, err
		}
	}
	return b, nil
}

var errBoardChanged = errors.New("白板有新版本，请查看最新内容后再修改")

// 新版本、本人关系和本次工具回执一起提交。服务重启后不会把同一次修改再做一遍。
func (s *Store) changeBoard(tx *sql.Tx, actor, room string, a whiteboard.Args) (boardView, error) {
	var b boardView
	if a.Action == "create" {
		var ok bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM conversations WHERE id=? AND kind='group' AND
 (?='user' OR EXISTS(SELECT 1 FROM participants WHERE conversation_id=? AND member_id=?)))`, room, actor, room, actor).Scan(&ok); err != nil {
			return b, err
		}
		if !ok {
			return b, fmt.Errorf("请指定自己所在的群")
		}
		b = boardView{ID: s.ids.New("board"), Room: room, Phase: "planning"}
	} else {
		var err error
		b, err = openBoard(tx, actor, whiteboard.Args{ID: a.ID})
		if err != nil {
			return b, err
		}
	}
	switch a.Action {
	case "create", "edit":
		if a.Action == "edit" && a.Version != b.Version {
			return b, fmt.Errorf("%w（当前第 %d 版）", errBoardChanged, b.Version)
		}
		if a.Title != nil {
			b.Title = *a.Title
		}
		if strings.TrimSpace(b.Title) == "" {
			return b, fmt.Errorf("请填写白板标题")
		}
		if a.Phase != nil {
			b.Phase = *a.Phase
		}
		if !slices.Contains(whiteboard.Phases, b.Phase) {
			return b, fmt.Errorf("未知的白板阶段 %q", b.Phase)
		}
		if a.Status != nil {
			b.Status = *a.Status
		}
		if a.Content != nil {
			b.Content = *a.Content
		}
		if len(a.Edits) > 0 {
			if a.Content != nil {
				return b, fmt.Errorf("请用 content 替换全文或用 edits 局部修改，二选一")
			}
			body, err := artifact.ApplyEdits(b.Content, a.Edits)
			if err != nil {
				return b, err
			}
			b.Content = body
		}
		b.Version++
		_, err := tx.Exec(`INSERT INTO board_versions(id,conversation_id,version,title,phase,status,content,editor_id,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?)`, b.ID, b.Room, b.Version, b.Title, b.Phase, b.Status, b.Content, actor, now())
		if err != nil {
			return b, err
		}
		// 每次保存都默认加入，即使之前退出过。随本次保存明确选择不参与时仍以本人选择为准。
		fallthrough
	case "participate":
		if a.Participating == nil {
			a.Participating = new(true)
		}
	case "follow":
		if a.Following == nil {
			a.Following = new(true)
		}
	default:
		return b, fmt.Errorf("未知的白板操作 %q", a.Action)
	}
	if a.Participating != nil || a.Following != nil {
		if a.Participating != nil {
			b.Participating = *a.Participating
		}
		if a.Following != nil {
			b.Following = *a.Following
		}
		_, err := tx.Exec(`INSERT INTO board_relations(board_id,member_id,participating,following) VALUES(?,?,?,?)
 ON CONFLICT(board_id,member_id) DO UPDATE SET participating=excluded.participating,following=excluded.following`, b.ID, actor, b.Participating, b.Following)
		if err != nil {
			return b, err
		}
	}
	return openBoard(tx, actor, whiteboard.Args{ID: b.ID})
}

// 人和角色走相同的读写流程。只刷新界面，绝不在这里写消息、创建工作或推进已读位置。
func (s *Store) boardAction(ctx context.Context, c Conversation, actor, runID string, a whiteboard.Args) (any, error) {
	room := ""
	if c.Kind == "group" {
		room = c.ID
	}
	if a.Room != nil {
		room = *a.Room
	}
	var result any
	err := s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		switch a.Action {
		case "list":
			result, err = boardViews(tx, actor, room, a, false)
		case "read":
			result, err = openBoard(tx, actor, a)
		default:
			result, err = s.changeBoard(tx, actor, room, a)
		}
		if err != nil {
			return err
		}
		if runID != "" && a.Action != "read" && a.Action != "list" {
			_, err = tx.ExecContext(ctx, "UPDATE tool_runs SET result=?,status='succeeded' WHERE id=?", asJSON(result), runID)
		}
		return err
	})
	return result, err
}

func (u *toolUse) board(a whiteboard.Args) (any, error) {
	result, err := u.box.Store.boardAction(u.ctx, u.room, u.member.ID, u.run.ID, a)
	u.receiptSaved = err == nil && a.Action != "read" && a.Action != "list"
	if b, ok := result.(boardView); ok && err == nil && a.Action != "read" {
		u.box.Hub.publish(u.box.Hub.boards, b.Room)
	}
	return result, err
}

func (a *API) whiteboards(w http.ResponseWriter, r *http.Request) {
	var args whiteboard.Args
	// 白板允许整篇编辑，沿用作品的完整正文语义。
	if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
		respond(w, 400, map[string]string{"error": "白板参数无效"})
		return
	}
	result, err := a.engine.Store.boardAction(r.Context(), Conversation{}, "user", "", args)
	if err != nil {
		code := 400
		if errors.Is(err, errBoardChanged) {
			code = 409
		}
		respond(w, code, map[string]string{"error": err.Error()})
		return
	}
	if b, ok := result.(boardView); ok && args.Action != "read" {
		a.engine.Hub.publish(a.engine.Hub.boards, b.Room)
	}
	respond(w, 200, result)
}

// 没有群消息就不作判断。个人活动只带跨群近况，群里参与者能直接接着做。
// 同时参与和关注时，查询仍只有一行。暂停或完结不改变关系，可随时主动回读。
func (s *Store) sceneBoards(c Conversation, member string) ([]boardView, error) {
	if c.Kind != "group" && c.Kind != "personal" {
		return nil, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return boardViews(tx, member, c.ID, whiteboard.Args{}, true)
}

// 只换当前现场里的白板，不向历史追加快照，不碰已交付的消息或整理过的便笺。
func (s *Store) refreshBoards(c Conversation, member string, messages []ChatMessage) error {
	if c.Kind != "group" && c.Kind != "personal" {
		return nil
	}
	for i := len(messages) - 1; i >= 0; i-- {
		scene := sceneFields(messages[i])
		if scene == nil {
			continue
		}
		boards, err := s.sceneBoards(c, member)
		if err != nil {
			return err
		}
		if len(boards) == 0 && scene["whiteboards"] == nil {
			return nil
		}
		if len(boards) == 0 {
			delete(scene, "whiteboards")
		} else {
			raw := asJSON(boards)
			if string(scene["whiteboards"]) == raw {
				return nil
			}
			scene["whiteboards"] = json.RawMessage(raw)
		}
		messages[i].Content = asJSON(scene)
		messages[i].PendingDelivery = true
		return nil
	}
	return nil
}
