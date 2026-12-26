package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"drop_by/internal/shortid"
	_ "modernc.org/sqlite"
)

type Store struct {
	ids         shortid.Pool
	inFlight    sync.Map   // 工具按工作、成员及调用号串行；资料问答按私聊串行，两者使用不同类型的键。
	appPaths    sync.Map   // appKey → *appPathIndex。每份索引由对应的存档写锁保护。
	activeTools sync.Map   // *activeTool → struct{}，只在工具执行期间登记，同一工作可能有多位成员。
	usageMu     sync.Mutex // 预留入账和登记处理者之间，扫描不能抢先接手。
	activeUsage map[int64]bool
	path        string
	recallModel recallEncoderProcess
	db          *sql.DB
	userStateMu sync.Mutex // 只保护进度连接的首次打开和关闭，聊天不等这把锁。
	userState   *sql.DB
	lock        *os.File
}

// 聊天和用户进度各用自己的连接，文件创建时只允许当前用户读写。
func openPrivateDB(path string) (*sql.DB, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	// 同一份聊天数据只能由一个服务进程调度。进程退出后内核会释放锁，
	// 不用猜测过期时间，也不会把另一个运行中的服务误当成崩溃恢复。
	lock, err := os.OpenFile(filepath.Join(dir, "server.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("这份数据已有服务在运行，请使用现有服务或选择另一数据目录")
	}
	opened := false
	defer func() {
		if !opened {
			lock.Close()
		}
	}()
	path := filepath.Join(dir, "dropby.sqlite")
	db, err := openPrivateDB(path)
	if err != nil {
		return nil, err
	}
	s := &Store{activeUsage: make(map[int64]bool), db: db, path: path, lock: lock, recallModel: newRecallEncoder(dir)}
	// 旧库中的散列由旧成员号和工作号导出。直接启动会把已执行的调用当成新行动。
	// 首次切换先在独立副本上迁移记录和引用，再由正常服务打开迁好的库。
	var needsMigration bool
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='tool_runs')
		AND NOT EXISTS(SELECT 1 FROM pragma_table_info('tool_runs') WHERE name='call_id')`).Scan(&needsMigration)
	if err != nil || needsMigration {
		db.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("此数据库仍使用旧记录号，请先运行 scripts/migrate_short_ids.py 生成短号副本")
	}
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS capability_installs(id TEXT PRIMARY KEY,kind TEXT NOT NULL,name TEXT NOT NULL,source TEXT NOT NULL,origin TEXT NOT NULL,version TEXT NOT NULL,member_id TEXT NOT NULL,created_at TEXT NOT NULL,spec TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS managed_capabilities(kind TEXT NOT NULL,name TEXT NOT NULL,install_id TEXT NOT NULL REFERENCES capability_installs(id),enabled INTEGER NOT NULL,PRIMARY KEY(kind,name));
CREATE TABLE IF NOT EXISTS skill_settings(name TEXT PRIMARY KEY, directory TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS members(id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS conversations(id TEXT PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, revision INTEGER NOT NULL DEFAULT 0,
 discussion_paused INTEGER NOT NULL DEFAULT 0, research_paused INTEGER NOT NULL DEFAULT 0, guidance TEXT NOT NULL DEFAULT '', next_explore INTEGER NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS participants(conversation_id TEXT NOT NULL REFERENCES conversations(id), member_id TEXT NOT NULL REFERENCES members(id), PRIMARY KEY(conversation_id,member_id));
CREATE TABLE IF NOT EXISTS messages(seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, conversation_id TEXT NOT NULL REFERENCES conversations(id), author_id TEXT NOT NULL,
 body TEXT NOT NULL, reply_to TEXT NOT NULL DEFAULT '', mentions TEXT NOT NULL DEFAULT '[]', evidence TEXT NOT NULL DEFAULT '[]', notify INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS messages_room_seq ON messages(conversation_id,seq);
CREATE INDEX IF NOT EXISTS messages_room_time ON messages(conversation_id,rtrim(created_at,'Z'),seq);
CREATE TABLE IF NOT EXISTS message_images(message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
 position INTEGER NOT NULL,name TEXT NOT NULL,mime TEXT NOT NULL,width INTEGER NOT NULL,height INTEGER NOT NULL,data BLOB NOT NULL,PRIMARY KEY(message_id,position));
CREATE TABLE IF NOT EXISTS message_media(message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
 position INTEGER NOT NULL,name TEXT NOT NULL,mime TEXT NOT NULL,size INTEGER NOT NULL,PRIMARY KEY(message_id,position));
CREATE TABLE IF NOT EXISTS message_media_blocks(message_id TEXT NOT NULL,position INTEGER NOT NULL,offset INTEGER NOT NULL,data BLOB NOT NULL,
 PRIMARY KEY(message_id,position,offset),FOREIGN KEY(message_id,position) REFERENCES message_media(message_id,position) ON DELETE CASCADE);
CREATE TABLE IF NOT EXISTS message_cards(message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,card TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS message_artifact_quotes(message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,quote TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS message_reactions(message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
 emoji TEXT NOT NULL, actor_id TEXT NOT NULL, PRIMARY KEY(message_id,emoji,actor_id));
CREATE TABLE IF NOT EXISTS message_questions(message_id TEXT PRIMARY KEY REFERENCES messages(id), question TEXT NOT NULL,
 status TEXT NOT NULL DEFAULT 'open', response_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS memories(id TEXT PRIMARY KEY, member_id TEXT NOT NULL REFERENCES members(id), conversation_id TEXT NOT NULL, body TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS work(id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL REFERENCES conversations(id), member_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL,
 instruction TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', source_id TEXT NOT NULL, status TEXT NOT NULL, due_at INTEGER NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, result TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS work_due ON work(status,due_at);
CREATE INDEX IF NOT EXISTS work_source ON work(source_id);
CREATE TABLE IF NOT EXISTS participation(work_id TEXT NOT NULL REFERENCES work(id), member_id TEXT NOT NULL, action TEXT NOT NULL,
 reason TEXT NOT NULL, selected INTEGER NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS working_contexts(conversation_id TEXT NOT NULL, member_id TEXT NOT NULL REFERENCES members(id), seen INTEGER NOT NULL, messages TEXT NOT NULL, PRIMARY KEY(conversation_id,member_id));
CREATE TABLE IF NOT EXISTS action_checkpoints(id TEXT PRIMARY KEY, work_id TEXT NOT NULL REFERENCES work(id), member_id TEXT NOT NULL, revision INTEGER NOT NULL, seen INTEGER NOT NULL, messages TEXT NOT NULL, UNIQUE(work_id,member_id));
CREATE INDEX IF NOT EXISTS participation_work ON participation(work_id);
CREATE TABLE IF NOT EXISTS tool_runs(id TEXT PRIMARY KEY, work_id TEXT NOT NULL REFERENCES work(id), conversation_id TEXT NOT NULL, member_id TEXT NOT NULL, name TEXT NOT NULL, arguments TEXT NOT NULL,
 result TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT NOT NULL, call_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS workspace_file_blocks(run_id TEXT NOT NULL REFERENCES tool_runs(id) ON DELETE CASCADE,
 offset INTEGER NOT NULL,data BLOB NOT NULL,PRIMARY KEY(run_id,offset));
CREATE TABLE IF NOT EXISTS generated_images(run_id TEXT NOT NULL REFERENCES tool_runs(id) ON DELETE CASCADE,
 position INTEGER NOT NULL,mime TEXT NOT NULL,width INTEGER NOT NULL,height INTEGER NOT NULL,size_bytes INTEGER NOT NULL,
 data BLOB NOT NULL,encrypted_edit_state TEXT NOT NULL DEFAULT '',provider TEXT NOT NULL DEFAULT '',model TEXT NOT NULL DEFAULT '',
 created_at TEXT NOT NULL,PRIMARY KEY(run_id,position));
CREATE TABLE IF NOT EXISTS artifacts(id TEXT NOT NULL, version INTEGER NOT NULL, conversation_id TEXT NOT NULL REFERENCES conversations(id), member_id TEXT NOT NULL,
 title TEXT NOT NULL, content TEXT NOT NULL, source_id TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY(id,version));
CREATE TABLE IF NOT EXISTS usage(day TEXT PRIMARY KEY, calls INTEGER NOT NULL DEFAULT 0, cost_micros INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0);
` + voiceSchema)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initArtifacts(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initApps(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initProactivity(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initUsageCalls(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initWorkHistory(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initIM(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initVoiceDelivery(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initWindowColumns(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initParticipation(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initMemories(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initUserUnderstanding(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initPersonalActivity(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initPersonality(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initBoards(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.initToolIdentities(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.recoverUsageAtStartup(); err != nil {
		db.Close()
		return nil, err
	}
	if err = s.recoverWorkspace(); err != nil {
		db.Close()
		return nil, err
	}
	// 上一个服务在浏览器调用中退出，无法确认网站是否已经收到输入。恢复时交付
	// 原调用的未确认回执，绝不把它当作还在运行或需要重发的操作。
	if _, err = db.Exec(`UPDATE tool_runs SET status='unconfirmed',
	    result='{"browser":{"execution":"unconfirmed"},"error":"浏览器操作因服务退出中断，结果未确认"}'
	    WHERE name='browser' AND status='running' AND result=''`); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.Exec(`UPDATE tool_runs SET status='unconfirmed',
	    result='{"error":"生图请求因服务退出中断，结果未确认"}'
	    WHERE name='generate_image' AND status='running' AND result=''`); err != nil {
		db.Close()
		return nil, err
	}
	// 进程退出不等于工作完成。只读网络行动可再次执行，已保存的工具记录会回到上下文。
	_, err = db.Exec(`UPDATE work SET status='pending', result=CASE WHEN result='' THEN '上次运行因服务退出中断；继续前请检查已有工具结果和最新聊天。' ELSE result END WHERE status='running'`)
	if err != nil {
		db.Close()
		return nil, err
	}
	if err = s.recoverVoice(); err != nil {
		db.Close()
		return nil, err
	}
	opened = true
	return s, nil
}
func (s *Store) Close() error {
	s.recallModel.close()
	err := s.db.Close()
	s.userStateMu.Lock()
	if s.userState != nil {
		err = errors.Join(err, s.userState.Close())
	}
	s.userStateMu.Unlock()
	if s.lock != nil {
		s.lock.Close()
	}
	return err
}

func (s *Store) Members() ([]Member, error) {
	rows, e := s.db.Query(`SELECT data FROM members ORDER BY rowid`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	result := []Member{}
	for rows.Next() {
		var raw string
		var m Member
		if e = rows.Scan(&raw); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(raw), &m); e != nil {
			return nil, e
		}
		result = append(result, m)
	}
	return result, rows.Err()
}
func (s *Store) Member(id string) (Member, error) {
	var raw string
	var m Member
	e := s.db.QueryRow(`SELECT data FROM members WHERE id=?`, id).Scan(&raw)
	if e != nil {
		return m, e
	}
	e = json.Unmarshal([]byte(raw), &m)
	return m, e
}
func (s *Store) AddMember(m Member) error {
	return s.insertMember(m, nil)
}

// AddMemberAndRhythm 把人物和初始节律放进同一次提交。节律无效时成员也不会留下。
func (s *Store) AddMemberAndRhythm(m Member, rhythm wakeRhythm) error {
	return s.insertMember(m, &rhythm)
}

func (s *Store) insertMember(m Member, rhythm *wakeRhythm) error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.Exec(`INSERT INTO members(id,data) VALUES(?,?)`, m.ID, asJSON(m)); e != nil {
		return e
	}
	if _, e = tx.Exec(`INSERT INTO personal_activity(member_id) VALUES(?)`, m.ID); e != nil {
		return e
	}
	if e = recordProfileVersion(tx, m, "created", "创建时的人物说明", nil); e != nil {
		return e
	}
	if rhythm != nil {
		if e = installWakeTx(tx, m.ID, *rhythm); e != nil {
			return e
		}
	}
	return tx.Commit()
}

func (s *Store) CreateConversation(name, kind string, ids []string, interval time.Duration, portrait ...string) (Conversation, error) {
	c := Conversation{ID: s.ids.New("room"), Name: name, Kind: kind, MemberIDs: ids, UpdatedAt: now()}
	if kind == "group" && len(portrait) > 0 {
		c.Avatar = portrait[0]
	}
	tx, e := s.db.Begin()
	if e != nil {
		return c, e
	}
	defer tx.Rollback()
	// 同一成员与当前真人只有一条私聊，连续经历不会被重复创建的会话割裂。
	if kind == "direct" && len(ids) == 1 {
		var existing string
		e = tx.QueryRow(`SELECT c.id FROM conversations c JOIN participants p ON p.conversation_id=c.id WHERE c.kind='direct' AND p.member_id=?`, ids[0]).Scan(&existing)
		if e == nil {
			tx.Rollback()
			return s.Conversation(existing)
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return c, e
		}
	}
	// 新相识不必等真人先开口；一分钟后给成员第一次自主判断机会。
	_, e = tx.Exec(`INSERT INTO conversations(id,name,kind,next_explore,updated_at,avatar) VALUES(?,?,?,?,?,?)`, c.ID, name, kind, time.Now().Add(min(interval, time.Minute)).UnixMilli(), c.UpdatedAt, c.Avatar)
	if e != nil {
		return c, e
	}
	for _, id := range ids {
		if _, e = tx.Exec(`INSERT INTO participants VALUES(?,?)`, c.ID, id); e != nil {
			return c, e
		}
	}
	return c, tx.Commit()
}

func (s *Store) Conversation(id string) (Conversation, error) {
	var c Conversation
	e := s.db.QueryRow(`SELECT id,name,kind,revision,discussion_paused,research_paused,guidance,updated_at,avatar,archived_at FROM conversations WHERE id=?`, id).Scan(&c.ID, &c.Name, &c.Kind, &c.Revision, &c.DiscussionPaused, &c.ResearchPaused, &c.Guidance, &c.UpdatedAt, &c.Avatar, &c.ArchivedAt)
	if e != nil {
		return c, e
	}
	rows, e := s.db.Query(`SELECT member_id FROM participants WHERE conversation_id=? ORDER BY rowid`, id)
	if e != nil {
		return c, e
	}
	defer rows.Close()
	c.MemberIDs = []string{}
	for rows.Next() {
		var v string
		if e = rows.Scan(&v); e != nil {
			return c, e
		}
		c.MemberIDs = append(c.MemberIDs, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return c, e
	}
	return c, e
}
func (s *Store) Conversations() ([]Conversation, error) {
	rows, e := s.db.Query(`SELECT id FROM conversations ORDER BY updated_at DESC`)
	if e != nil {
		return nil, e
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return nil, e
		}
		ids = append(ids, id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	result := []Conversation{}
	for _, id := range ids {
		c, e := s.Conversation(id)
		if e != nil {
			return nil, e
		}
		// 预览看实际发生时间，增量同步仍用最后写入的序号。UTC 时间去掉结尾的 Z
		// 再比较，整秒不会排到同一秒的小数部分之后。
		e = s.db.QueryRow(`SELECT CASE WHEN EXISTS(SELECT 1 FROM voice_turns WHERE message_id=messages.id) THEN '[语音通话]' WHEN body<>'' THEN body WHEN EXISTS(SELECT 1 FROM message_images WHERE message_id=messages.id) THEN '[图片]' ELSE coalesce((SELECT CASE WHEN mime LIKE 'audio/%' THEN '[音频]' WHEN mime LIKE 'video/%' THEN '[视频]' ELSE '[文件] '||name END FROM message_media WHERE message_id=messages.id ORDER BY position LIMIT 1),(SELECT '《'||json_extract(quote,'$.title')||'》' FROM message_artifact_quotes WHERE message_id=messages.id),(SELECT '[白板] '||json_extract(quotes,'$[0].title') FROM message_board_quotes WHERE message_id=messages.id),'') END,
 (SELECT seq FROM messages WHERE conversation_id=?1 AND NOT (author_id='system' AND substr(id,1,7)='budget_') ORDER BY seq DESC LIMIT 1)
 FROM messages WHERE conversation_id=?1 AND NOT (author_id='system' AND substr(id,1,7)='budget_')
 ORDER BY rtrim(created_at,'Z') DESC,seq DESC LIMIT 1`, id).Scan(&c.LastMessage, &c.LastSeq)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return nil, e
		}
		result = append(result, c)
	}
	return result, nil
}

func (s *Store) latestMessageSeq(ctx context.Context, room string) (int64, error) {
	var seq int64
	// 与会话详情保持相同的可见范围。空会话返回 0，已删除的会话则返回 ErrNoRows。
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((
		SELECT seq FROM messages WHERE conversation_id=c.id
		AND NOT (author_id='system' AND substr(id,1,7)='budget_')
		ORDER BY seq DESC LIMIT 1
	), 0) FROM conversations c WHERE c.id=?`, room).Scan(&seq)
	return seq, err
}

func (s *Store) Messages(room string, before int64, limit int) ([]Message, error) {
	if before <= 0 {
		before = 1 << 62
	}
	return s.chatMessagePage(room, 0, before, limit, false)
}

// 行动读取按已交付位置续接；limit=-1 使用 SQLite 的无条数上限查询。
func (s *Store) messagesAfter(room string, after, before int64, limit int) ([]Message, error) {
	if before <= 0 {
		before = 1 << 62
	}
	// 自动交付使用轻微整理后的说法。界面、主动读取和引用仍从 messages 取原文。
	result, err := s.chatMessagePage(room, after, before, limit, false)
	for i := range result {
		if result[i].voiceClean != "" {
			result[i].Body = result[i].voiceClean
		}
	}
	return result, err
}

// 最近消息从末尾取；按成员给出的起点续读时从最早的新增开始取，避免漏掉中间的发言。
func (s *Store) chatMessagePage(room string, after, before int64, limit int, forward bool) ([]Message, error) {
	return s.queryChatPage(room, after, before, limit, forward, false)
}

func (s *Store) queryChatPage(room string, after, before int64, limit int, forward, cards bool) ([]Message, error) {
	var visible string
	if cards {
		visible = voiceCardFilter
	}
	order := "DESC"
	if forward {
		order = "ASC"
	}
	rows, e := s.db.Query(`SELECT `+chatMessageColumns+` FROM (SELECT * FROM messages WHERE conversation_id=? AND seq>? AND seq<? AND NOT (author_id='system' AND substr(id,1,7)='budget_') `+visible+` ORDER BY seq `+order+` LIMIT ?) m LEFT JOIN message_questions q ON q.message_id=m.id ORDER BY m.seq`, room, after, before, limit)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	result := []Message{}
	for rows.Next() {
		m, err := scanChatMessage(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	// 当前连接池只开一条连接，先结束消息读取再解析成果引用，避免嵌套查询等待自己。
	rows.Close()
	return result, s.attachChatMessageDetails(result)
}

func (s *Store) attachChatMessageDetails(result []Message) error {
	if err := s.attachMessageArtifacts(result); err != nil {
		return err
	}
	return s.attachMessageReactions(result)
}

// 列表和按 ID 回读共用消息解码，保留引用、问题和原始作者信息。
const boardQuotesColumn = `(SELECT quotes FROM message_board_quotes WHERE message_id=m.id)`
const artifactQuoteColumn = `(SELECT quote FROM message_artifact_quotes WHERE message_id=m.id)`

// 转写和发送的消息共用原话编号。原文回读用 messages，只有实际发送才会
// 唤醒文字聊天、计入发送动态。把后者放在一个查询中，避免各入口分别判断。
const sentMessages = `(SELECT * FROM messages
 WHERE NOT EXISTS (SELECT 1 FROM voice_turns WHERE message_id=messages.id))`

const chatMessageColumns = `m.seq,m.id,m.conversation_id,m.author_id,m.body,coalesce((SELECT call_id FROM voice_turns WHERE message_id=m.id),0),coalesce((SELECT clean FROM voice_turns WHERE message_id=m.id),''),m.reply_to,m.mentions,m.evidence,m.notify,m.created_at,COALESCE(q.question,''),COALESCE(q.status,''), (SELECT json_group_array(json_object('name',name,'mime',mime,'width',width,'height',height)) FROM (SELECT name,mime,width,height FROM message_images WHERE message_id=m.id ORDER BY position)),
 (SELECT json_group_array(json_object('position',position,'name',name,'mime',mime,'size',size)) FROM (SELECT position,name,mime,size FROM message_media WHERE message_id=m.id ORDER BY position)),
 COALESCE((SELECT card FROM message_cards WHERE message_id=m.id),''),` + artifactQuoteColumn + `,` + boardQuotesColumn + `,` + historicalCitations

func scanChatMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var mentions, evidence, question, images, media, card, sources string
	var quote, boards []byte
	if e := row.Scan(&m.Seq, &m.ID, &m.ConversationID, &m.AuthorID, &m.Body, &m.VoiceCall, &m.voiceClean, &m.ReplyTo, &mentions, &evidence, &m.Notify, &m.CreatedAt, &question, &m.QuestionStatus, &images, &media, &card, &quote, &boards, &sources); e != nil {
		return m, e
	}
	if sources != "" && sources != "[]" {
		m.Body = linksFromResults(sources).render(m.Body)
	}
	if len(boards) > 0 {
		if err := json.Unmarshal(boards, &m.Whiteboards); err != nil {
			return m, err
		}
	}
	if len(quote) > 0 {
		if err := json.Unmarshal(quote, &m.ArtifactQuote); err != nil {
			return m, err
		}
	}
	json.Unmarshal([]byte(mentions), &m.Mentions)
	json.Unmarshal([]byte(evidence), &m.Evidence)
	if err := json.Unmarshal([]byte(images), &m.Images); err != nil {
		return m, err
	}
	if err := json.Unmarshal([]byte(media), &m.Media); err != nil {
		return m, err
	}
	m.setAttachmentURLs()
	if card != "" {
		if err := json.Unmarshal([]byte(card), &m.Card); err != nil {
			return m, err
		}
		if m.Card != nil && m.Card.Kind == "poll" {
			m.cardForViewer = m.Card
			visible := m.Card.visibleTo("")
			m.Card = &visible
		}
	}
	if question != "" {
		if e := json.Unmarshal([]byte(question), &m.Question); e != nil {
			return m, e
		}
	}
	return m, nil
}
func insertMessage(tx *sql.Tx, m Message) error {
	// 发送时记下当轮委托。工作以后可能改由另一通电话继续，先前分享的作品不能跟着转移。
	// 挂断时补发的回复自带当时的委托号，即使同项工作已经开始下一轮也不变。
	_, e := tx.Exec(`INSERT INTO messages(id,conversation_id,author_id,body,reply_to,mentions,evidence,notify,created_at,work_id,inline_html,voice_request_id)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,coalesce(nullif(?,''),(SELECT voice_request_id FROM work WHERE id=?)))`, m.ID, m.ConversationID, m.AuthorID, m.Body, m.ReplyTo, asJSON(m.Mentions), asJSON(m.Evidence), m.Notify, m.CreatedAt, m.workID, m.inlineHTML, m.voiceRequest, m.workID)
	if e != nil {
		return e
	}
	if e = insertChatCard(tx, m); e != nil {
		return e
	}
	for _, item := range m.Media {
		if e = insertChatMedia(tx, m.ID, item); e != nil {
			return fmt.Errorf("保存消息 %s 的附件 %d: %w", m.ID, item.Position, e)
		}
	}
	if e = insertChatImages(tx, m); e != nil {
		return e
	}
	if len(m.Whiteboards) > 0 {
		if e = insertBoardQuotes(tx, m); e != nil {
			return e
		}
	}
	if m.ArtifactQuote != nil {
		if _, e = tx.Exec(`INSERT INTO message_artifact_quotes(message_id,quote) VALUES(?,?)`, m.ID, asJSON(m.ArtifactQuote)); e != nil {
			return e
		}
	}
	if m.Question != nil {
		if _, e = tx.Exec(`INSERT INTO message_questions(message_id,question,status) VALUES(?,?,'open')`, m.ID, asJSON(m.Question)); e != nil {
			return e
		}
	}
	_, e = tx.Exec(`UPDATE conversations SET updated_at=?1 WHERE id=?2 AND rtrim(updated_at,'Z')<rtrim(?1,'Z')`, m.CreatedAt, m.ConversationID)
	return e
}

// 普通新消息只追加待读内容与持久唤醒，不撤销正在形成的回复。
// 明确停止仍在事务内提升控制修订，使旧执行无法越过用户控制。
func (s *Store) AddUserMessage(m Message, interval time.Duration) error {
	return s.addUserMessage(m, new(int64))
}

// 只把这次停止指令实际取得的修订号交给调度器。事务外另查当前版本可能把
// 同时发生的人物或群设置变更也当成暂停讨论，导致旧工作跳过版本检查。
func (s *Store) addUserMessage(m Message, stopRevision *int64) error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var archivedAt string
	if e = tx.QueryRow(`SELECT archived_at FROM conversations WHERE id=?`, m.ConversationID).Scan(&archivedAt); e != nil {
		return e
	}
	if archivedAt != "" {
		return errGroupArchived
	}
	if m.ReplyTo != "" {
		var exists int
		e = tx.QueryRow(`SELECT count(*) FROM messages WHERE id=? AND conversation_id=?`, m.ReplyTo, m.ConversationID).Scan(&exists)
		if e != nil {
			return e
		}
		if exists == 0 {
			return fmt.Errorf("引用消息不属于当前聊天")
		}
	}
	if e = s.flushRoomVoice(tx, m.ConversationID); e != nil {
		return e
	}
	if e = insertMessage(tx, m); e != nil {
		return e
	}
	// 真人发言与本群自动接话计数清零一起提交，角色发消息不经过此入口。
	if _, e = tx.Exec(`UPDATE group_reply_state SET entries=0 WHERE conversation_id=? AND entries<>0`, m.ConversationID); e != nil {
		return e
	}
	// 发自己的话就继续聊天。立即收起选项，避免模型请求尚未完成时问题仍占住界面；
	// 自由回答是否属于这个问题，稍后由语义判断确认，绝不要求额外点“跳过”。
	if _, e = tx.Exec(`UPDATE message_questions SET status=CASE WHEN message_id=? THEN 'answered' ELSE 'dismissed' END,response_id=? WHERE status='open' AND message_id IN (SELECT id FROM messages WHERE conversation_id=?)`, m.ReplyTo, m.ID, m.ConversationID); e != nil {
		return e
	}
	// 极明确的停止在接收消息的事务中立即生效，不等待模型、预算或后台轮询。
	// 这也让正在执行的研究在看到新修订后无法发布旧结果。
	discussion, research := explicitStop(m)
	// 真人重新接话恢复讨论，研究暂停保持原样；无需为这一既有行为调用模型。
	if !discussion {
		if _, e = tx.Exec(`UPDATE conversations SET discussion_paused=0 WHERE id=?`, m.ConversationID); e != nil {
			return e
		}
	}
	if discussion || research {
		if e = tx.QueryRow(`UPDATE conversations SET revision=revision+1 WHERE id=? RETURNING revision`, m.ConversationID).Scan(stopRevision); e != nil {
			return e
		}
		if discussion {
			if _, e = tx.Exec(`UPDATE conversations SET discussion_paused=1 WHERE id=?`, m.ConversationID); e != nil {
				return e
			}
		}
		if research {
			if _, e = tx.Exec(`UPDATE conversations SET research_paused=1 WHERE id=?`, m.ConversationID); e != nil {
				return e
			}
			if _, e = tx.Exec(`UPDATE work SET status='stopped' WHERE conversation_id=? AND kind IN ('research','revisit') AND status IN ('pending','running','waiting_budget','paused')`, m.ConversationID); e != nil {
				return e
			}
		}
	}
	if _, e = tx.Exec(`UPDATE work SET status='superseded' WHERE conversation_id=? AND kind NOT IN ('research','revisit') AND (status IN ('pending','waiting_budget') OR (? AND status='running'))`, m.ConversationID, discussion || research); e != nil {
		return e
	}
	w := Work{ID: s.ids.New("work"), ConversationID: m.ConversationID, Kind: "chat", Instruction: m.Body, SourceID: m.ID, Status: "pending", DueAt: time.Now().UnixMilli(), CreatedAt: now()}
	if e = insertWork(tx, w); e != nil {
		return e
	}
	return tx.Commit()
}

type activeTool struct {
	workID string
	cancel context.CancelFunc
}

// 先登记再查工作状态。停止事务若先完成，调用会读到终态；若后完成，
// 事务能找到这次调用。执行结束即注销，复用同一个工作 ID 不会串到下一次调用。
func (s *Store) watchTool(ctx context.Context, workID string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	active := &activeTool{workID, cancel}
	s.activeTools.Store(active, struct{}{})
	return ctx, func() {
		s.activeTools.Delete(active)
		cancel()
	}
}

// 调整工作或群成员可能一次停止整个事项。以事务内最终的工作状态为准，
// 不根据发出指令的人或所在群猜测有哪些调用该停。回滚不能中断正在进行的工具。
func (s *Store) guardWorkChanges(room string, revision int64, fn func(*sql.Tx) error) error {
	var stops []context.CancelFunc
	err := s.Guard(room, revision, func(tx *sql.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		var err error
		s.activeTools.Range(func(key, _ any) bool {
			active := key.(*activeTool)
			var stopped bool
			err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM work WHERE id=? AND status='stopped')", active.workID).Scan(&stopped)
			if stopped {
				stops = append(stops, active.cancel)
			}
			return err == nil
		})
		return err
	})
	if err == nil {
		for _, stop := range stops {
			stop()
		}
	}
	return err
}

func (s *Store) Guard(room string, revision int64, fn func(*sql.Tx) error) error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var current int64
	if room == "" {
		if e = fn(tx); e != nil {
			return e
		}
		return tx.Commit()
	}
	if e = tx.QueryRow(`SELECT revision FROM conversations WHERE id=?`, room).Scan(&current); e != nil {
		return e
	}
	if current != revision {
		return ErrStale
	}
	if e = fn(tx); e != nil {
		return e
	}
	return tx.Commit()
}
func (s *Store) Publish(m Message, revision int64, actionID ...string) error {
	return s.Guard(m.ConversationID, revision, func(tx *sql.Tx) error {
		if err := publishMessage(tx, m); err != nil {
			return err
		}
		if len(actionID) > 0 {
			_, err := tx.Exec("DELETE FROM action_checkpoints WHERE id=?", actionID[0])
			return err
		}
		return nil
	})
}

func publishMessage(tx *sql.Tx, m Message) error {
	var paused bool
	var archivedAt string
	if e := tx.QueryRow(`SELECT discussion_paused, archived_at FROM conversations WHERE id=?`, m.ConversationID).Scan(&paused, &archivedAt); e != nil {
		return e
	}
	if archivedAt != "" {
		return errGroupArchived
	}
	if paused && m.AuthorID != "system" {
		return ErrStale
	}
	// 成员离群后，旧任务即便读到了新的修订号也不能继续发言。
	if m.AuthorID != "user" && m.AuthorID != "system" {
		var present int
		if err := tx.QueryRow(`SELECT count(*) FROM participants WHERE conversation_id=? AND member_id=?`, m.ConversationID, m.AuthorID).Scan(&present); err != nil {
			return err
		}
		if present != 1 {
			return ErrStale
		}
	}
	// AI 之间接话也可引用原消息，但不能把另一场景的原文带进来。
	if m.ReplyTo != "" {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM messages WHERE id=? AND conversation_id=?`, m.ReplyTo, m.ConversationID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			// 引用只是定位辅助。成员输错 ID 时保留正文，不把一次可选引用变成发言失败。
			if m.AuthorID == "user" {
				return fmt.Errorf("引用的原消息不在当前聊天中")
			}
			m.ReplyTo = ""
		}
	}
	if err := insertMessage(tx, m); err != nil {
		return err
	}
	return nil
}
func (s *Store) SystemMessage(room, id, body string) error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var n int
	if e = tx.QueryRow(`SELECT count(*) FROM messages WHERE id=?`, id).Scan(&n); e != nil {
		return e
	}
	if n > 0 {
		return nil
	}
	if e = insertMessage(tx, Message{ID: id, ConversationID: room, AuthorID: "system", Body: body, CreatedAt: now()}); e != nil {
		return e
	}
	return tx.Commit()
}

func insertWork(tx *sql.Tx, w Work) error {
	if w.RootID == "" {
		w.RootID = w.ID
	}
	_, e := tx.Exec(`INSERT INTO work(id,conversation_id,member_id,kind,instruction,reason,source_id,status,due_at,created_at,root_id,autonomous,assigned_by,parent_id,first_speakers,context_sources,voice_request_id) VALUES(?,nullif(?,''),?,?,?,?,?,?,?,?,?,?,?,?,?,?,nullif(?,''))`, w.ID, w.ConversationID, w.MemberID, w.Kind, w.Instruction, w.Reason, w.SourceID, w.Status, w.DueAt, w.CreatedAt, w.RootID, w.Autonomous, w.AssignedBy, w.ParentID, asJSON(w.FirstSpeakers), asJSON(w.ContextSources), w.voiceRequest)
	return e
}

const workColumns = `id,coalesce(conversation_id,''),member_id,kind,instruction,reason,source_id,status,due_at,attempts,result,created_at,root_id,autonomous,assigned_by,parent_id,first_speakers,budget_required,context_sources,coalesce(original_source_id,''),
 coalesce(voice_request_id,''),coalesce((SELECT call_id FROM voice_requests WHERE work_id=voice_request_id),0)`

func scanWork(rows interface{ Scan(...any) error }) (Work, error) {
	var w Work
	var audience, sources string
	e := rows.Scan(&w.ID, &w.ConversationID, &w.MemberID, &w.Kind, &w.Instruction, &w.Reason, &w.SourceID, &w.Status, &w.DueAt, &w.Attempts, &w.Result, &w.CreatedAt, &w.RootID, &w.Autonomous, &w.AssignedBy, &w.ParentID, &audience, &w.BudgetRequired, &sources, &w.OriginalSourceID, &w.voiceRequest, &w.voiceCall)
	decode(audience, &w.FirstSpeakers)
	if e == nil {
		e = json.Unmarshal([]byte(sources), &w.ContextSources)
	}
	return w, e
}
func (s *Store) Works(room string) ([]Work, error) {
	rows, e := s.db.Query(`SELECT `+workColumns+` FROM work WHERE coalesce(conversation_id,'')=? ORDER BY created_at DESC LIMIT 50`, room)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []Work{}
	for rows.Next() {
		w, e := scanWork(rows)
		if e != nil {
			return nil, e
		}
		list = append(list, w)
	}
	return list, rows.Err()
}

func (s *Store) Participations(room string) ([]Participation, error) {
	rows, err := s.db.Query(`SELECT p.work_id,p.member_id,p.action,p.reason,p.selected,p.created_at FROM participation p JOIN work w ON w.id=p.work_id WHERE w.conversation_id=? ORDER BY p.rowid DESC LIMIT 40`, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Participation{}
	for rows.Next() {
		var p Participation
		if err := rows.Scan(&p.WorkID, &p.MemberID, &p.Action, &p.Reason, &p.Selected, &p.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}
func (s *Store) DueWorks() ([]Work, error) {
	return s.dueWorks(true, true, true)
}

// 在原有批次上限之前过滤。缺少某个供应商凭据的排队工作不占用其他场景的名额。
func (s *Store) dueWorks(chat, research, exploration bool) ([]Work, error) {
	rows, e := s.db.Query(`SELECT `+workColumns+` FROM work
WHERE (status='pending' OR (status='waiting_budget' AND budget_required=0)) AND due_at<=?
  AND CASE WHEN kind='research' THEN ? WHEN coalesce(conversation_id,'')='' THEN ? ELSE ? END
ORDER BY CASE kind WHEN 'chat' THEN 0 WHEN 'share' THEN 1 WHEN 'revisit' THEN 2 WHEN 'research' THEN 2 ELSE 3 END,created_at LIMIT 100`,
		time.Now().UnixMilli(), research, exploration, chat)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []Work{}
	for rows.Next() {
		w, e := scanWork(rows)
		if e != nil {
			return nil, e
		}
		list = append(list, w)
	}
	return list, rows.Err()
}
func (s *Store) Claim(id string) (bool, error) {
	r, e := s.db.Exec(`UPDATE work SET status='running',attempts=attempts+1 WHERE id=? AND status IN ('pending','waiting_budget')`, id)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	return n == 1, e
}
func (s *Store) Finish(w Work, status, result string, due time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if result != "" && !strings.HasPrefix(result, identityRevisionRetry) {
		// 人物编辑可能晚于本轮工作开始，甚至发生在网络请求返回错误的同时。
		// 保存错误不能冲掉更新事务写下的先后关系，否则预算恢复会重放旧偏好。
		var previous string
		err := tx.QueryRow(`SELECT result FROM work WHERE id=?`, w.ID).Scan(&previous)
		if err != nil {
			return err
		}
		if strings.HasPrefix(previous, identityRevisionRetry) {
			result = identityRevisionRetry + "\n" + result
		}
	}
	changed, err := tx.Exec(`UPDATE work SET status=?,result=CASE WHEN ?='' AND ?<>'done' THEN result ELSE ? END,due_at=?,budget_required=? WHERE id=? AND status='running'`, status, result, status, result, due.UnixMilli(), w.BudgetRequired, w.ID)
	if err != nil {
		return err
	}
	count, err := changed.RowsAffected()
	if err != nil {
		return err
	}
	// 一次自主活动结束时，如果下一次已经落在过去，就从结束时刻重抽。
	// 不把运行期间错过的那次立刻再开一遍。恢复中的同一次活动保持原时间。
	if count > 0 && w.Kind == "explore" && w.ConversationID == "" && status != "pending" && status != "waiting_budget" && status != "paused" && status != "running" {
		if err := rollWakeIfDue(tx, w.MemberID, time.Now()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Memories(member, room string) ([]Memory, error) {
	rows, e := s.db.Query(memorySelect+` WHERE m.member_id=? AND (m.conversation_id=? OR m.conversation_id='') ORDER BY m.updated_at DESC,m.rowid DESC LIMIT 30`, member, room)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []Memory{}
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}
func (s *Store) ToolRuns(room, work string) ([]ToolRun, error) {
	rows, e := s.db.Query(`SELECT id,work_id,conversation_id,member_id,name,arguments,result,status,created_at,reread_at FROM tool_runs WHERE conversation_id=? AND (?='' OR work_id=?) ORDER BY created_at DESC LIMIT 30`, room, work, work)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []ToolRun{}
	for rows.Next() {
		var r ToolRun
		var args string
		if e = rows.Scan(&r.ID, &r.WorkID, &r.ConversationID, &r.MemberID, &r.Name, &args, &r.Result, &r.Status, &r.CreatedAt, &r.RereadAt); e != nil {
			return nil, e
		}
		r.Arguments = json.RawMessage(args)
		list = append(list, r)
	}
	return list, rows.Err()
}
func (s *Store) RecordTool(r ToolRun) error {
	_, e := s.db.Exec(`INSERT INTO tool_runs(id,work_id,conversation_id,member_id,name,arguments,result,status,created_at,call_id,reread_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, r.ID, r.WorkID, r.ConversationID, r.MemberID, r.Name, string(r.Arguments), r.Result, r.Status, r.CreatedAt, r.CallID, r.RereadAt)
	return e
}
func (s *Store) Artifacts(room string) ([]Artifact, error) {
	rows, e := s.db.Query(`WITH visible AS (SELECT * FROM artifacts a WHERE `+visibleArtifactSQL+`)
 SELECT a.id,coalesce(a.conversation_id,''),a.member_id,a.title,a.content,a.version,a.source_id,a.created_at,a.format FROM visible a
 WHERE version=(SELECT max(version) FROM visible b WHERE b.id=a.id) ORDER BY created_at DESC`, room, "", room)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	result := []Artifact{}
	for rows.Next() {
		var a Artifact
		if e = rows.Scan(&a.ID, &a.ConversationID, &a.MemberID, &a.Title, &a.Content, &a.Version, &a.SourceID, &a.CreatedAt, &a.Format); e != nil {
			return nil, e
		}
		result = append(result, a)
	}
	return result, rows.Err()
}
func (s *Store) ArtifactVersions(id string) ([]Artifact, error) {
	return s.artifactHistory("", id)
}

// 个人草稿和跨群分享按原有可见范围取历史，不能用一次分享推导出整条版本链。
func (s *Store) artifactHistory(room, id string) ([]Artifact, error) {
	query := `SELECT id,coalesce(conversation_id,''),member_id,title,content,version,source_id,created_at,format FROM artifacts a WHERE a.id=?`
	args := []any{id}
	if room != "" {
		query += " AND " + visibleArtifactSQL
		args = append(args, room, "", room)
	}
	rows, e := s.db.Query(query+" ORDER BY version DESC", args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	list := []Artifact{}
	for rows.Next() {
		var a Artifact
		if e = rows.Scan(&a.ID, &a.ConversationID, &a.MemberID, &a.Title, &a.Content, &a.Version, &a.SourceID, &a.CreatedAt, &a.Format); e != nil {
			return nil, e
		}
		list = append(list, a)
	}
	return list, rows.Err()
}
