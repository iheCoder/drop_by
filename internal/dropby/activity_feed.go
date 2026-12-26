package dropby

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/browser"
	"drop_by/internal/observe"
)

const activityPageSize = 12

// Full work context is visible in its originating room or the owner's private
// view. Other rooms see only the messages they actually received.
const activityScope = `(w.conversation_id=? OR (w.conversation_id IS NULL AND w.member_id=?))`

func activityScopeMember(c Conversation) string {
	if c.Kind == "direct" && len(c.MemberIDs) == 1 {
		return c.MemberIDs[0]
	}
	return ""
}

const listedActivityTools = `'whiteboard','browser','generate_image','web','search','read_page','save_artifact','send_message','send_private','ask_question','chat_card','schedule_work','schedule_exploration','schedule_followup','cancel_work','delegate_work','close_responsibility','apply_instruction','set_wakeup_rhythm','workspace','run_command','workspace_file','switch_mode','external_recall','recall','search_capabilities','call_mcp_tool','install_capability','install_skill','install_mcp','build_environment','load_skill','artifact_app'`

type activityKey struct {
	At         string
	WorkID     string
	Member     string
	LocalWork  bool
	MessageIDs string
}

func (k activityKey) cursor() string { return k.At + "|" + k.WorkID + "|" + k.Member }

// 同名作品不能靠标题定位。只把本次成功回执的版本引用随摘要返回，
// 正文仍在点击时按当前聊天的可见范围读取。
type activitySave struct {
	ID       string `json:"id"`
	Version  int    `json:"version"`
	Title    string `json:"title"`
	Readable bool   `json:"readable,omitempty"`
}

type activityFact struct {
	Count          int    `json:"count,omitempty"`
	Label          string `json:"label"`
	Text           string `json:"text"`
	More           string `json:"more,omitempty"`
	At             string `json:"at,omitempty"`
	MessageExcerpt bool   `json:"message_excerpt,omitempty"`
}

type activityEntry struct {
	WorkID   string         `json:"work_id"`
	MemberID string         `json:"member_id"`
	At       string         `json:"at"`
	Title    string         `json:"title"`
	Trigger  string         `json:"trigger,omitempty"`
	Facts    []activityFact `json:"facts"`
	Saves    []activitySave `json:"saves,omitempty"`
	Failed   bool           `json:"failed,omitempty"`
	Running  bool           `json:"running,omitempty"`
	Status   string         `json:"status,omitempty"`
	SourceID string         `json:"source_id,omitempty"`
}

type activityMessage struct {
	ID       string    `json:"id"`
	AuthorID string    `json:"author_id"`
	Body     string    `json:"body"`
	At       string    `json:"at"`
	Question *Question `json:"question,omitempty"`
	ReplyTo  string    `json:"-"`
}

type activityDetail struct {
	FailureReason string `json:"failure_reason,omitempty"`
	activityEntry
	Source         *activityMessage        `json:"source,omitempty"`
	Messages       []activityMessage       `json:"messages,omitempty"`
	Tools          []ToolRun               `json:"tools,omitempty"`
	Browser        []browser.Step          `json:"browser,omitempty"`
	Errors         []observe.ActivityEvent `json:"errors,omitempty"`
	Work           *Work                   `json:"work,omitempty"`
	ReplyReference bool                    `json:"reply_reference,omitempty"`
}

func (s *Store) activityPlans(c Conversation) ([]Work, error) {
	rows, err := s.db.Query(`SELECT `+workColumns+` FROM work w WHERE `+activityScope+`
 AND w.kind IN ('research','revisit') AND substr(w.id,1,13)<>'coordination_'
 AND w.status IN ('pending','running','waiting_budget','paused')
 ORDER BY w.due_at,w.rowid`, c.ID, activityScopeMember(c))
	if err != nil {
		return nil, err
	}
	var plans = []Work{}
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		plans = append(plans, w)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range plans {
		d, err := s.workSummary(plans[i])
		if err != nil {
			return nil, err
		}
		plans[i].Display = &d
	}
	return plans, nil
}

// Start from real deliveries in this room and give each message exactly one
// owner card. A stored work ID wins over a legacy receipt or observation.
// Messages without a verified link are still actions in their own right.
func (s *Store) activityKeys(c Conversation, before activityKey, only string, limit int, deliveriesJSON, activeJSON string) ([]activityKey, error) {
	rows, err := s.db.Query(`
WITH scope AS MATERIALIZED (
 SELECT w.id,w.created_at,w.member_id,w.status
 FROM work w WHERE (w.conversation_id=:room OR (w.conversation_id IS NULL AND w.member_id=:personal))
 AND (:only='' OR w.id=:only)
), room_messages AS MATERIALIZED (
 SELECT id,author_id,created_at,work_id
 FROM `+sentMessages+` WHERE conversation_id=:room AND author_id NOT IN ('user','system')
), receipts AS (
 SELECT m.id,min(t.work_id) AS work_id FROM tool_runs t
 JOIN room_messages m ON m.author_id=t.member_id AND m.work_id=''
 AND m.id=CASE WHEN json_valid(t.result) THEN json_extract(t.result,
  CASE t.name WHEN 'ask_question' THEN '$.id' ELSE '$.message_id' END) END
 JOIN work w ON w.id=t.work_id
 WHERE t.status='succeeded' AND t.name IN ('send_message','send_private','ask_question') AND json_extract(t.arguments,'$.reaction') IS NULL
 GROUP BY m.id HAVING count(DISTINCT t.work_id)=1
), observed AS (
 SELECT m.id,min(w.id) AS work_id FROM json_each(:deliveries) e
 JOIN room_messages m ON m.id=json_extract(e.value,'$.message_id') AND m.author_id=json_extract(e.value,'$.member_id') AND m.work_id=''
 JOIN work w ON w.id=json_extract(e.value,'$.work_id')
 GROUP BY m.id HAVING count(DISTINCT w.id)=1
), linked AS (
 SELECT m.*,coalesce(w.id,r.work_id,o.work_id,m.id) AS card_id
 FROM room_messages m LEFT JOIN work w ON w.id=m.work_id AND m.work_id<>''
 LEFT JOIN receipts r ON r.id=m.id LEFT JOIN observed o ON o.id=m.id
), received AS (
 SELECT card_id,author_id,max(julianday(created_at)) AS position,json_group_array(id) AS messages
 FROM linked WHERE :only='' OR card_id=:only GROUP BY card_id,author_id
), tool_activity AS (
 SELECT w.id,t.member_id,max(julianday(t.created_at)) AS position
 FROM scope w JOIN tool_runs t ON t.work_id=w.id
 WHERE (t.conversation_id=:room OR t.conversation_id='')
  AND t.name IN (`+listedActivityTools+`,'remember')
  AND (t.name IN ('recall','external_recall') OR NOT json_valid(t.arguments) OR coalesce(json_extract(t.arguments,'$.conversation_id'),'') IN ('',:room))
  AND NOT (t.name='send_message' AND json_valid(t.arguments) AND json_extract(t.arguments,'$.reaction') IS NOT NULL)
 GROUP BY w.id,t.member_id
), active_runs AS (
 SELECT w.id,ac.member_id
 FROM scope w JOIN action_checkpoints ac ON ac.work_id=w.id
 WHERE w.status='running'
 UNION
 SELECT w.id,json_extract(e.value,'$.member_id')
 FROM json_each(:active) e
 JOIN scope w ON w.id=json_extract(e.value,'$.work_id')
 WHERE w.status='running'
), owners AS (
 SELECT id,member_id FROM tool_activity
 UNION SELECT id,member_id FROM active_runs
 UNION SELECT w.id,p.member_id FROM scope w JOIN participation p ON p.work_id=w.id
 WHERE p.action IN ('speak','act','error')
 UNION SELECT w.id,w.member_id FROM scope w WHERE w.status='failed' AND w.member_id<>''
 UNION SELECT card_id,author_id FROM received
), keys AS (
 SELECT id,member_id FROM owners
 UNION ALL SELECT w.id,'' FROM scope w WHERE w.status='failed'
 AND NOT EXISTS(SELECT 1 FROM owners o WHERE o.id=w.id)
), ordered AS (
 SELECT strftime('%Y-%m-%dT%H:%M:%fZ',
  CASE
   WHEN r.position IS NULL AND ta.position IS NULL THEN julianday(w.created_at)
   ELSE max(coalesce(r.position,0),coalesce(ta.position,0))
  END) AS position,
        k.id,k.member_id,w.id IS NOT NULL AS local_work,coalesce(r.messages,'[]') AS messages
 FROM keys k LEFT JOIN scope w ON w.id=k.id
 LEFT JOIN received r ON r.card_id=k.id AND r.author_id=k.member_id
 LEFT JOIN tool_activity ta ON ta.id=k.id AND ta.member_id=k.member_id
)
SELECT position,id,member_id,local_work,messages FROM ordered
WHERE :at='' OR position<:at OR (position=:at AND (id>:id OR (id=:id AND member_id>:member)))
ORDER BY position DESC,id,member_id LIMIT :limit`,
		sql.Named("room", c.ID), sql.Named("personal", activityScopeMember(c)), sql.Named("only", only),
		sql.Named("deliveries", deliveriesJSON), sql.Named("active", activeJSON), sql.Named("at", before.At), sql.Named("id", before.WorkID),
		sql.Named("member", before.Member), sql.Named("limit", limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []activityKey
	for rows.Next() {
		var k activityKey
		if err := rows.Scan(&k.At, &k.WorkID, &k.Member, &k.LocalWork, &k.MessageIDs); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

type activityArgs struct {
	Action       string          `json:"action"`
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Query        string          `json:"query"`
	URL          string          `json:"url"`
	URLs         []string        `json:"urls"`
	Title        string          `json:"title"`
	Instruction  string          `json:"instruction"`
	Text         string          `json:"text"`
	RoomID       string          `json:"conversation_id"`
	Options      []string        `json:"options"`
	Member       string          `json:"member_id"`
	Prompt       string          `json:"prompt"`
	Mode         string          `json:"mode"`
	Command      string          `json:"command"`
	Path         string          `json:"path"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind"`
	Environment  string          `json:"environment"`
	Tools        []string        `json:"tools"`
	Types        []string        `json:"types"`
	SQL          int             `json:"sql"`
	Keyword      json.RawMessage `json:"keyword"`
	Pattern      string          `json:"pattern"`
	OnlineQuery  string          `json:"online_query"`
	Hint         string          `json:"hint"`
	MessageID    string          `json:"message_id"`
	Option       *int            `json:"option"`
	Entry        string          `json:"entry"`
	ChangeBody   string          `json:"change_body"`
	ChangeAction string          `json:"change_action"`
	ChangeCount  int             `json:"change_count"`
}

type activityReceipt struct {
	ID         string `json:"id"`
	MessageID  string `json:"message_id"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	Title      string `json:"title"`
	WorkID     string `json:"work_id"`
	Work       struct {
		ID string `json:"id"`
	} `json:"work"`
	Status       string                     `json:"status"`
	Reused       bool                       `json:"reused"`
	Mode         string                     `json:"mode"`
	Name         string                     `json:"name"`
	Path         string                     `json:"path"`
	Kind         string                     `json:"kind"`
	ChangeCount  int                        `json:"change_count"`
	ChangeAction string                     `json:"change_action"`
	Memory       *struct{ ID, Body string } `json:"memory"`
}

func (s *Store) actionTools(c Conversation, k activityKey, detail bool) ([]ToolRun, error) {
	// The list only needs small receipt fields. Complete original tool records
	// are read on demand, including any additional steps within this action.
	query := `
SELECT id,work_id,conversation_id,member_id,name,arguments,result,status,created_at
FROM tool_runs WHERE work_id=? AND member_id=? AND (conversation_id=? OR conversation_id='')
ORDER BY rowid`
	if !detail {
		query = `
SELECT id,work_id,conversation_id,member_id,name,
 CASE WHEN name='browser' THEN arguments WHEN json_valid(arguments) THEN json_object(
  'action',json_extract(arguments,'$.action'),'id',json_extract(arguments,'$.id'),'query',json_extract(arguments,'$.query'),'type',json_extract(arguments,'$.type'),
  'url',json_extract(arguments,'$.url'),'urls',json_extract(arguments,'$.urls'),'title',json_extract(arguments,'$.title'),
  'instruction',json_extract(arguments,'$.instruction'),'text',json_extract(arguments,'$.text'),
  'target',json_extract(arguments,'$.target'),'reaction',json_extract(arguments,'$.reaction'),
  'conversation_id',json_extract(arguments,'$.conversation_id'),
  'options',json_extract(arguments,'$.options'),'member_id',json_extract(arguments,'$.member_id'),
  'prompt',substr(json_extract(arguments,'$.prompt'),1,200),
  'mode',json_extract(arguments,'$.mode'),
  'command',substr(json_extract(arguments,'$.command'),1,240),
  'path',json_extract(arguments,'$.path'),'name',json_extract(arguments,'$.name'),'kind',json_extract(arguments,'$.kind'),
  'environment',json_extract(arguments,'$.environment'),
  'tools',json_extract(arguments,'$.tools'),'types',json_extract(arguments,'$.types'),
  'sql',CASE WHEN json_extract(arguments,'$.sql') IS NOT NULL AND json_extract(arguments,'$.sql')<>'' THEN 1 END,
  'keyword',json_extract(arguments,'$.keyword'),
  'pattern',substr(json_extract(arguments,'$.pattern'),1,80),
  'online_query',json_extract(arguments,'$.online[0].query'),'hint',json_extract(arguments,'$.hints[0]'),
  'message_id',json_extract(arguments,'$.message_id'),'option',json_extract(arguments,'$.option'),
  'entry',substr(json_extract(arguments,'$.entry'),1,120),
  'change_body',substr(coalesce(json_extract(arguments,'$.changes[0].body'),json_extract(arguments,'$.changes[0].reason')),1,240),
  'change_action',json_extract(arguments,'$.changes[0].action'),
  'change_count',CASE WHEN json_type(arguments,'$.changes')='array' THEN json_array_length(arguments,'$.changes') END) ELSE '{}' END,
 CASE WHEN name='browser' AND json_valid(result) THEN json_object(
  'url',json_extract(result,'$.url'),'title',json_extract(result,'$.title'),'tab',json_extract(result,'$.tab'),
  'activity',json_extract(result,'$.activity'),'execution',json_extract(result,'$.execution'),
  'browser',json_object('activity',json_extract(result,'$.browser.activity'),'execution',json_extract(result,'$.browser.execution')),
  'observation_error',json_extract(result,'$.observation_error'))
 WHEN name='web' AND json_valid(result) AND json_type(result,'$.pages')='array' THEN
  (SELECT json_object('pages',json_group_array(json_object('url',json_extract(value,'$.url'),'error',json_extract(value,'$.error'),'reused',json_extract(value,'$.reused')))) FROM json_each(tool_runs.result,'$.pages'))
 WHEN json_valid(result) THEN json_object(
  'id',json_extract(result,'$.id'),'message_id',json_extract(result,'$.message_id'),
  'artifact_id',json_extract(result,'$.artifact_id'),'version',CASE WHEN name='save_artifact' THEN json_extract(result,'$.version') END,'title',json_extract(result,'$.title'),
  'work_id',coalesce(json_extract(result,'$.work_id'),json_extract(result,'$.work.id')),
  'status',json_extract(result,'$.status'),'reused',CASE WHEN json_extract(result,'$.reused') THEN json('true') ELSE json('false') END,
  'mode',json_extract(result,'$.mode'),'name',json_extract(result,'$.name'),'path',json_extract(result,'$.path'),
  'kind',json_extract(result,'$.kind'),
  'change_count',CASE WHEN json_type(result,'$.changes')='array' THEN json_array_length(result,'$.changes') END,
  'change_action',json_extract(result,'$.changes[0].action'),
  'memory',CASE WHEN json_extract(result,'$.memory.id') IS NOT NULL THEN json_object('id',json_extract(result,'$.memory.id'),'body',substr(json_extract(result,'$.memory.body'),1,240)) END) ELSE '{}' END,
 status,created_at
FROM tool_runs WHERE work_id=? AND member_id=? AND (conversation_id=? OR conversation_id='')
 AND name IN (` + listedActivityTools + `,'remember')
ORDER BY rowid`
	}
	rows, err := s.db.Query(query, k.WorkID, k.Member, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []ToolRun
	for rows.Next() {
		var r ToolRun
		var args string
		if err = rows.Scan(&r.ID, &r.WorkID, &r.ConversationID, &r.MemberID, &r.Name, &args, &r.Result, &r.Status, &r.CreatedAt); err != nil {
			return nil, err
		}
		// Explicitly targeted operations may have another room's arguments.
		// recall / external_recall 的 conversation_id 是查阅范围，行动仍属于当前聊天。
		var target struct {
			Target   string
			Reaction *reactionChange
			Room     string `json:"conversation_id"`
		}
		json.Unmarshal([]byte(args), &target)
		crossRoomTarget := r.Name != "recall" && r.Name != "external_recall" && target.Room != "" && target.Room != c.ID
		if crossRoomTarget || (r.Name == "send_message" && target.Reaction != nil) || ((r.Name == "send_private" || target.Target == "private") && r.Status != "succeeded" && c.Kind != "direct") {
			continue
		}
		if detail && !json.Valid([]byte(args)) {
			args = asJSON(args)
		}
		r.Arguments = json.RawMessage(args)
		// 列表使用每次真实请求的结果，详情仍保留未改动的统一工具参数和回执。
		if !detail && r.Name == "web" {
			var input activityArgs
			decode(args, &input)
			r.Name = "read_page"
			if input.Query != "" || input.Type == "search" {
				r.Name = "search"
			}
			var batch struct {
				Pages []struct {
					URL, Error string
					Reused     int
				}
			}
			if json.Unmarshal([]byte(r.Result), &batch) == nil && len(batch.Pages) > 0 {
				for _, page := range batch.Pages {
					step := r
					step.Arguments = json.RawMessage(asJSON(map[string]string{"url": page.URL}))
					step.Result = asJSON(map[string]bool{"reused": page.Reused != 0})
					if page.Error != "" {
						step.Status = "failed"
					}
					runs = append(runs, step)
				}
				continue
			}
			if len(input.URLs) > 0 {
				for _, u := range input.URLs {
					step := r
					step.Arguments = json.RawMessage(asJSON(map[string]string{"url": u}))
					runs = append(runs, step)
				}
				continue
			}
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// A delivery receipt alone is insufficient: verify that the message exists in
// this room, and prefer its actual text over the requested text.
func (s *Store) activityMessages(room, member, idsJSON string) ([]activityMessage, error) {
	rows, err := s.db.Query(`
SELECT m.id,m.author_id,m.body,m.created_at,m.reply_to,coalesce(q.question,''),`+historicalCitations+`
FROM messages m LEFT JOIN message_questions q ON q.message_id=m.id
WHERE m.conversation_id=? AND (?='' OR m.author_id=?)
 AND m.id IN (SELECT value FROM json_each(?))
ORDER BY m.seq`, room, member, member, idsJSON)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []activityMessage
	for rows.Next() {
		var m activityMessage
		var question, sources string
		if err := rows.Scan(&m.ID, &m.AuthorID, &m.Body, &m.At, &m.ReplyTo, &question, &sources); err != nil {
			return nil, err
		}
		if sources != "" && sources != "[]" {
			m.Body = linksFromResults(sources).render(m.Body)
		}
		if question != "" {
			decode(question, &m.Question)
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}

func latestTimestamp(values ...string) string {
	best := ""
	var bestTime time.Time
	hasTime := false
	for _, v := range values {
		if v == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, v)
		if err == nil {
			if !hasTime || t.After(bestTime) {
				best = v
				bestTime = t
				hasTime = true
			}
		} else if !hasTime && v > best {
			best = v
		}
	}
	return best
}

func (a *API) memberLiveLabel(w Work, member string) string {
	if a.engine == nil || w.ID == "" || member == "" {
		return ""
	}
	ranks := map[string]int{"explore": 0, "read": 1, "think": 2, "tools": 3, "reply": 4}
	bestRank := -1
	bestLabel := ""
	for _, act := range a.engine.currentActivities() {
		if act.WorkID != w.ID || act.MemberID != member {
			continue
		}
		rank, ok := ranks[act.Kind]
		if !ok {
			continue
		}
		if rank > bestRank {
			bestRank = rank
			bestLabel = act.Label
		}
	}
	return bestLabel
}

func (a *API) activityActiveJSON(c Conversation) string {
	if a.engine == nil {
		return "[]"
	}
	type activeItem struct {
		WorkID   string `json:"work_id"`
		MemberID string `json:"member_id"`
	}
	var items []activeItem
	for _, act := range a.engine.currentActivities() {
		// 群聊快速判断是否参与的短暂 read 不提前造卡片；进入正式思考、工具、回复或探索后按工作精确入列。
		if act.WorkID == "" || act.MemberID == "" || act.Kind == "read" {
			continue
		}
		if act.ConversationID != c.ID && !(c.Kind == "direct" && act.ConversationID == "" && act.Kind == "explore") {
			continue
		}
		items = append(items, activeItem{WorkID: act.WorkID, MemberID: act.MemberID})
	}
	if len(items) == 0 {
		return "[]"
	}
	return asJSON(items)
}

func (a *API) loadActivity(c Conversation, k activityKey, events []observe.ActivityEvent, detail bool) (activityDetail, error) {
	s := a.engine.Store
	d := activityDetail{activityEntry: activityEntry{WorkID: k.WorkID, MemberID: k.Member, At: k.At}}
	var err error
	d.Messages, err = s.activityMessages(c.ID, k.Member, k.MessageIDs)
	if err != nil {
		return d, err
	}

	// An incoming delivery from a different room exposes only the received
	// messages. An unlinked historical message follows the same path.
	var latestAt string
	for _, m := range d.Messages {
		latestAt = latestTimestamp(latestAt, m.At)
	}
	if latestAt != "" {
		d.At = latestAt
	}
	if k.LocalWork {
		w, err := scanWork(s.db.QueryRow(`SELECT `+workColumns+` FROM work w WHERE w.id=? AND `+activityScope, k.WorkID, c.ID, activityScopeMember(c)))
		if err != nil {
			return d, err
		}
		d.Work = &w
		if latestAt == "" {
			d.At = w.CreatedAt
		}
		switch {
		case w.voiceCall != 0:
			d.Trigger = "通话委托"
		case w.AssignedBy != "":
			d.Trigger = "协作安排"
		case w.Kind == "research" || w.Kind == "revisit":
			d.Trigger = "后续安排"
		case w.SourceID != "":
			d.Trigger = "消息触发"
		default:
			d.Trigger = "自主触发"
		}
	}

	// A work source describes what prompted the work. An explicit reply can
	// still provide a quote when the original work or its source is unknown.
	sourceIDs := []string{}
	if d.Work != nil && d.Work.SourceID != "" {
		sourceIDs = append(sourceIDs, d.Work.SourceID)
	}
	for _, message := range d.Messages {
		if message.ReplyTo != "" && !slices.Contains(sourceIDs, message.ReplyTo) {
			sourceIDs = append(sourceIDs, message.ReplyTo)
		}
	}
	if len(sourceIDs) > 0 {
		sources, err := s.activityMessages(c.ID, "", asJSON(sourceIDs))
		if err != nil {
			return d, err
		}
		for _, id := range sourceIDs {
			if i := slices.IndexFunc(sources, func(m activityMessage) bool { return m.ID == id }); i >= 0 {
				d.SourceID = id
				if detail {
					d.Source = &sources[i]
					d.ReplyReference = d.Work == nil || id != d.Work.SourceID
				}
				break
			}
		}
	}
	if !k.LocalWork {
		err = s.activityCopy(c, &d, nil)
		return d, err
	}

	tools, err := s.actionTools(c, k, false)
	if err != nil {
		return d, err
	}
	for _, tool := range tools {
		latestAt = latestTimestamp(latestAt, tool.CreatedAt)
	}
	w := d.Work
	for _, event := range events {
		// Older observations may have no member. Only use those on a work
		// that names its one owner, or on the unattributed group failure row.
		if event.MemberID == k.Member || (event.MemberID == "" && k.Member == w.MemberID) {
			d.Errors = append(d.Errors, event)
		}
	}
	if detail {
		// Compose the same facts as the list before adding complete receipts.
		rawTools, err := s.actionTools(c, k, true)
		if err != nil {
			return d, err
		}
		for _, tool := range rawTools {
			// Do not bring another conversation's private message into this panel.
			switch tool.Name {
			case "chat_card", "send_private", "send_message", "ask_question":
				var card cardArgs
				if tool.Name == "chat_card" {
					_ = json.Unmarshal(tool.Arguments, &card)
					if card.Kind != "question" {
						break
					}
				}
				var r activityReceipt
				decode(tool.Result, &r)
				id := r.MessageID
				if tool.Name == "ask_question" || card.Kind == "question" {
					id = r.ID
				}
				if (tool.Status == "succeeded" || tool.Name == "send_private") && !slices.ContainsFunc(d.Messages, func(m activityMessage) bool { return m.ID == id }) {
					continue
				}
			}
			d.Tools = append(d.Tools, tool)
		}
	}
	var latestError string
	// Only a recorded failure can label the card as failed. An empty outcome or
	// a voluntary decision to stay quiet has no bearing on that state.
	var decision string
	err = s.db.QueryRow(`SELECT action,reason FROM participation WHERE work_id=? AND member_id=? ORDER BY rowid DESC LIMIT 1`, w.ID, k.Member).Scan(&decision, &latestError)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	d.Failed = decision == "error" || (w.Status == "failed" && (k.Member == w.MemberID || k.Member == ""))
	if decision == "error" && latestError != "" {
		d.FailureReason = latestError
	}
	// 群聊里同一项工作由多位成员各自推进。只把本人仍有断点、在途工具或按工作精确匹配的实时活动标为进行中，
	// 已经收尾的同伴保持已完成状态。排序和展示时间只取持久化的消息、工具或工作创建时间，不随思考起止回退。
	var liveLabel string
	if w.Status == "running" && !d.Failed && k.Member != "" {
		hasRunningTool := slices.ContainsFunc(tools, func(t ToolRun) bool { return t.Status == "running" })
		var hasCheckpoint bool
		if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM action_checkpoints WHERE work_id=? AND member_id=?)`, w.ID, k.Member).Scan(&hasCheckpoint); err != nil {
			return d, err
		}
		liveLabel = a.memberLiveLabel(*w, k.Member)
		d.Running = hasRunningTool || hasCheckpoint || liveLabel != "" || (w.MemberID != "" && w.MemberID == k.Member)
	}
	if latestAt != "" {
		d.At = latestAt
	}
	err = s.activityCopy(c, &d, tools)
	if err != nil {
		return d, err
	}
	if d.Running {
		if liveLabel != "" {
			d.Status = liveLabel
		} else {
			d.Status = "进行中"
		}
		if d.Title == "" {
			d.Title = d.Status
		}
	}
	if !detail {
		return d, nil
	}

	// 聊天成果只列出最新可见版本。个人作品可能只分享过第一版，不能据此
	// 给第二版也加阅读按钮。仅在详情里用阅读器原有的条件核对版次，不取正文。
	for i := range d.Saves {
		save := &d.Saves[i]
		err = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM artifacts a
			WHERE a.id=? AND a.version=? AND `+visibleArtifactSQL+`)`,
			save.ID, save.Version, c.ID, "", c.ID).Scan(&save.Readable)
		if err != nil {
			return d, err
		}
	}
	return d, nil
}

func displayActivityText(body string) string {
	if internalActivityText.MatchString(body) || json.Valid([]byte(body)) {
		return ""
	}
	return body
}

func activityExcerptLine(body string) string {
	runes := []rune(strings.Join(strings.Fields(body), " "))
	if len(runes) > 230 {
		return string(runes[:230]) + "…"
	}
	return string(runes)
}

func modeDisplayName(mode string) string {
	switch strings.TrimSpace(mode) {
	case "research":
		return "深入研究模式"
	case "quick_decision":
		return "快速决定模式"
	case "chat":
		return "普通聊天模式"
	default:
		return strings.TrimSpace(mode)
	}
}

func workspaceCommandSummary(command, env string) string {
	for _, line := range strings.Split(command, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			runes := []rune(strings.Join(strings.Fields(trimmed), " "))
			if len(runes) > 100 {
				return string(runes[:100]) + "…"
			}
			return string(runes)
		}
	}
	return strings.TrimSpace(env)
}

func (s *Store) externalRecallHint(args activityArgs) string {
	switch {
	case args.Member != "":
		return "查看" + s.activityMember(args.Member) + "的记录"
	case args.ID != "":
		return "回读工具结果"
	case args.SQL != 0:
		return "筛选工具记录"
	case len(args.Tools) > 0:
		names := make([]string, 0, min(2, len(args.Tools)))
		for _, name := range args.Tools {
			label := actionTitles[name]
			if label == "" {
				label = name
			}
			if !slices.Contains(names, label) && len(names) < 2 {
				names = append(names, label)
			}
		}
		if len(names) > 0 {
			return "查" + strings.Join(names, "、") + "记录"
		}
	case args.Pattern != "" || (len(args.Keyword) > 0 && string(args.Keyword) != "null" && string(args.Keyword) != `""` && string(args.Keyword) != "[]"):
		return "按关键词检索记录"
	}
	return "检索工具记录"
}

func recallHint(args activityArgs) string {
	if q := strings.TrimSpace(args.Query); q != "" {
		return activityExcerptLine(q)
	}
	typeNames := map[string]string{
		"artifact": "作品", "message": "聊天消息", "memory": "个人经历",
		"user_context": "关于我", "work": "工作记录", "whiteboard": "白板",
	}
	var labels []string
	for _, typ := range args.Types {
		name := typeNames[typ]
		if name == "" {
			name = typ
		}
		if !slices.Contains(labels, name) && len(labels) < 3 {
			labels = append(labels, name)
		}
	}
	if len(labels) > 0 {
		return strings.Join(labels, "、")
	}
	if args.ID != "" {
		return "查看指定记录"
	}
	return "检索历史记录"
}

func messageBatchBase(id string) string {
	parts := strings.Split(id, "_")
	if len(parts) == 3 && parts[0] == "msg" && parts[2] != "" {
		allDigits := true
		for _, r := range parts[2] {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return parts[0] + "_" + parts[1]
		}
	}
	return id
}

// 同一轮可能先回一句表态，随后再发最终结论（可能拆成多条连发气泡）。
// 卡片摘录取最新一次发送批次的第一条，既体现最新交付，又不落到连发气泡的末尾段。
func latestBatchPreview(messages []activityMessage) (string, *Question) {
	var question *Question
	var textMessages []activityMessage
	for _, message := range messages {
		if message.Question != nil {
			if question == nil {
				question = message.Question
			}
		} else if strings.TrimSpace(message.Body) != "" {
			textMessages = append(textMessages, message)
		}
	}
	if len(textMessages) == 0 {
		return "", question
	}
	latestBase := messageBatchBase(textMessages[len(textMessages)-1].ID)
	chosen := textMessages[len(textMessages)-1]
	for i := len(textMessages) - 1; i >= 0; i-- {
		if messageBatchBase(textMessages[i].ID) == latestBase {
			chosen = textMessages[i]
		} else {
			break
		}
	}
	return strings.SplitN(chosen.Body, "\n\n", 2)[0], question
}

func pageLocation(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return strings.TrimPrefix(u.Host, "www.") + u.RequestURI()
}

func rememberActionLabel(action string) string {
	switch strings.TrimSpace(action) {
	case "forget":
		return "按要求遗忘相关内容"
	case "retire":
		return "撤回原有判断"
	case "archive":
		return "归档过往情况"
	case "upsert":
		return "更新对你的了解"
	default:
		return ""
	}
}

func capabilitySearchHint(args activityArgs) string {
	if text := firstValue(strings.TrimSpace(args.Query), strings.TrimSpace(args.OnlineQuery), strings.TrimSpace(args.Hint)); text != "" {
		return text
	}
	switch args.Kind {
	case "skill":
		return "查找技能"
	case "tool":
		return "查找工具"
	default:
		return "查找本机工具与技能"
	}
}

func (s *Store) activityCopy(c Conversation, d *activityDetail, tools []ToolRun) error {
	var queries, pages, saves, modes []string
	var wsExports, wsImports, extRecallHints, recallHints, capHints, mcpNames, skillNames, appActions []string
	var wsRunCount, extRecallCount, recallCount, capCount, mcpCount, skillCount, appCount int
	var searchRunning, pageRunning, wsRunning, wsExportRunning, wsImportRunning bool
	var extRecallRunning, recallRunning, capRunning, mcpRunning, skillRunning, appRunning, noteRunning bool
	var runningQuery, runningPage, wsCommand, wsRunningCommand, wsRunningExport, wsRunningImport string
	var runningCapHint, runningNote, operation, note string
	var operations []activityFact
	var haveNote, freshSearch, freshPage bool
	artifactIDs := map[string]bool{}
	var failedSteps []string
	var browsed bool

	appendHint := func(dst *[]string, value string, maxItems int) {
		value = strings.TrimSpace(value)
		if value != "" && !slices.Contains(*dst, value) && len(*dst) < maxItems {
			*dst = append(*dst, value)
		}
	}
	// 运行中与已完成共用同一份工具参数解析：进行中只展示正在做的对象，不提前计入完成次数。
	for _, tool := range tools {
		if tool.Name == "browser" {
			d.Browser = append(d.Browser, browserActivity(tool))
			browsed = browsed || tool.Status == "succeeded"
			continue
		}
		label := actionTitles[tool.Name]
		if tool.Status == "failed" && label != "" && !slices.Contains(failedSteps, label) {
			failedSteps = append(failedSteps, label)
		}
		if tool.Status != "succeeded" && tool.Status != "running" {
			continue
		}
		isRunning := tool.Status == "running"
		if !isRunning {
			failedSteps = slices.DeleteFunc(failedSteps, func(failed string) bool { return failed == label })
		}
		var args activityArgs
		var receipt activityReceipt
		json.Unmarshal(tool.Arguments, &args)
		decode(tool.Result, &receipt)
		if tool.Name == "schedule_work" {
			if args.Action == "list" {
				continue
			}
			if args.Action == "cancel" {
				tool.Name = "cancel_work"
			}
		}
		switch tool.Name {
		case "switch_mode":
			if mode := modeDisplayName(firstValue(receipt.Mode, args.Mode)); mode != "" && !slices.Contains(modes, mode) {
				modes = append(modes, mode)
			}
		case "search":
			query := strings.TrimSpace(args.Query)
			if isRunning {
				searchRunning = true
				if query != "" {
					runningQuery = query
				}
			} else {
				if query != "" && !slices.Contains(queries, query) {
					queries = append(queries, query)
				}
				freshSearch = freshSearch || !receipt.Reused
			}
		case "read_page":
			loc := pageLocation(args.URL)
			if isRunning {
				pageRunning = true
				if loc != "" {
					runningPage = loc
				}
			} else if loc != "" {
				page, _ := url.Parse(args.URL)
				if !slices.Contains(pages, page.String()) {
					pages = append(pages, page.String())
				}
				freshPage = freshPage || !receipt.Reused
			}
		case "workspace", "run_command", "workspace_file":
			switch args.Action {
			case "export":
				name := firstValue(receipt.Name, args.Path, receipt.Path)
				if isRunning {
					wsExportRunning = true
					if name != "" {
						wsRunningExport = name
					}
				} else if name != "" && !slices.Contains(wsExports, name) {
					wsExports = append(wsExports, name)
				}
			case "import":
				name := firstValue(receipt.Name, args.Path, receipt.Path)
				if isRunning {
					wsImportRunning = true
					if name != "" {
						wsRunningImport = name
					}
				} else if name != "" && !slices.Contains(wsImports, name) {
					wsImports = append(wsImports, name)
				}
			default:
				cmd := workspaceCommandSummary(args.Command, args.Environment)
				if isRunning {
					wsRunning = true
					if cmd != "" {
						wsRunningCommand = cmd
					}
				} else {
					wsRunCount++
					if cmd != "" {
						wsCommand = cmd
					}
				}
			}
		case "external_recall":
			appendHint(&extRecallHints, s.externalRecallHint(args), 3)
			if isRunning {
				extRecallRunning = true
			} else {
				extRecallCount++
			}
		case "recall":
			appendHint(&recallHints, recallHint(args), 3)
			if isRunning {
				recallRunning = true
			} else {
				recallCount++
			}
		case "search_capabilities":
			hint := capabilitySearchHint(args)
			if isRunning {
				capRunning = true
				runningCapHint = hint
			} else {
				capCount++
				appendHint(&capHints, hint, 2)
			}
		case "call_mcp_tool":
			appendHint(&mcpNames, firstValue(args.Name, args.ID), 2)
			if isRunning {
				mcpRunning = true
			} else {
				mcpCount++
			}
		case "load_skill":
			appendHint(&skillNames, firstValue(args.Name, args.ID), 2)
			if isRunning {
				skillRunning = true
			} else {
				skillCount++
			}
		case "artifact_app":
			appendHint(&appActions, args.Action, 2)
			if isRunning {
				appRunning = true
			} else {
				appCount++
			}
		case "install_capability", "install_skill", "install_mcp", "build_environment":
			name := firstValue(args.Name, args.ID, args.Kind)
			more := ""
			if isRunning {
				more = "进行中"
			}
			fact := activityFact{Label: "安装扩展能力", Text: activityExcerptLine(name), More: more}
			if !slices.Contains(operations, fact) {
				operations = append(operations, fact)
			}
			if operation == "" {
				operation = "安装扩展能力"
			}
		case "generate_image":
			prompt := strings.TrimSpace(args.Prompt)
			more := ""
			if isRunning {
				more = "进行中"
			}
			operations = append(operations, activityFact{Label: "生成图片", Text: activityExcerptLine(prompt), More: more})
			if operation == "" {
				operation = "生成图片"
			}
		case "whiteboard":
			if args.Action == "create" || args.Action == "edit" {
				label := "更新白板"
				if args.Action == "create" {
					label = "新建白板"
				}
				more := ""
				if isRunning {
					more = "进行中"
				}
				operations = append(operations, activityFact{Label: label, Text: firstValue(receipt.Title, args.Title), More: more})
				if operation == "" {
					operation = label
				}
			}
		case "chat_card":
			var label, text string
			if args.MessageID != "" {
				switch {
				case args.Option != nil:
					label = "参与投票"
				case strings.TrimSpace(args.Entry) != "":
					label, text = "参与接龙", args.Entry
				default:
					label = "查看互动卡片"
				}
			} else {
				kind := firstValue(args.Kind, receipt.Kind)
				switch kind {
				case "question":
					if isRunning {
						label, text = "提问", args.Text
					}
				case "poll":
					label, text = "发起投票", args.Text
				case "chain":
					label, text = "发起接龙", args.Text
				case "reveal":
					label, text = "发布揭晓卡", args.Text
				}
			}
			if label != "" {
				more := ""
				if isRunning {
					more = "进行中"
				}
				fact := activityFact{Label: label, Text: activityExcerptLine(text), More: more}
				if !slices.Contains(operations, fact) {
					operations = append(operations, fact)
				}
				if operation == "" && label != "查看互动卡片" {
					operation = label
				}
			}
		case "save_artifact":
			title := firstValue(receipt.Title, args.Title)
			if isRunning {
				operations = append(operations, activityFact{Label: "保存", Text: activityExcerptLine(title), More: "进行中"})
				break
			}
			id := receipt.ArtifactID
			if id == "" {
				id = title
			}
			// 同次行动可以连续修改一篇作品，保留每个版次的入口。
			if title != "" {
				d.Saves = append(d.Saves, activitySave{ID: receipt.ArtifactID, Version: receipt.Version, Title: title})
				if !artifactIDs[id] {
					saves = append(saves, title)
					artifactIDs[id] = true
				}
			}
		case "remember":
			// 兼容旧版 memory 回执与当前 changes 回执。
			body := ""
			if receipt.Memory != nil {
				body = strings.SplitN(receipt.Memory.Body, "\n", 2)[0]
			}
			if body == "" && strings.TrimSpace(args.ChangeBody) != "" {
				body = strings.SplitN(strings.TrimSpace(args.ChangeBody), "\n", 2)[0]
			}
			if body == "" {
				body = rememberActionLabel(firstValue(receipt.ChangeAction, args.ChangeAction))
			}
			if isRunning {
				noteRunning = true
				if body != "" {
					runningNote = body
				}
			} else if receipt.Memory != nil || receipt.ChangeCount > 0 || args.ChangeCount > 0 {
				haveNote = true
				if note == "" {
					note = body
				}
			}
		case "schedule_work", "schedule_exploration", "schedule_followup", "cancel_work", "delegate_work", "close_responsibility", "apply_instruction", "set_wakeup_rhythm":
			labels := map[string]string{
				"schedule_work": "安排后续", "schedule_exploration": "安排后续", "schedule_followup": "安排后续", "cancel_work": "取消后续",
				"delegate_work": "安排协作", "close_responsibility": "结束分工", "apply_instruction": "更新约定", "set_wakeup_rhythm": "调整自主活动",
			}
			label := labels[tool.Name]
			if operation == "" || tool.Name == "cancel_work" {
				operation = label
			}
			plan, status := args.Instruction, ""
			if isRunning {
				status = "进行中"
			} else {
				target := receipt.WorkID
				if target == "" {
					target = receipt.Work.ID
				}
				if tool.Name == "cancel_work" && target == "" {
					target = args.ID
				}
				if target != "" {
					job, err := scanWork(s.db.QueryRow(`SELECT `+workColumns+` FROM work w WHERE w.id=? AND `+activityScope, target, c.ID, activityScopeMember(c)))
					if err == nil {
						plan = job.Instruction
						if job.Status == "done" {
							status = "现已结束"
						} else if job.Status == "stopped" {
							status = "已取消"
						} else if tool.Name == "cancel_work" {
							status = workStatusText(job)
						}
					} else if !errors.Is(err, sql.ErrNoRows) {
						return err
					}
				}
			}
			fact := activityFact{Label: label, Text: activityExcerptLine(displayActivityText(plan)), More: status}
			if !slices.Contains(operations, fact) {
				operations = append(operations, fact)
			}
		default:
			// Delivery is checked against the actual messages below.
		}
	}
	add := func(label, value, more string) {
		if value != "" {
			d.Facts = append(d.Facts, activityFact{Label: label, Text: activityExcerptLine(value), More: more})
		}
	}
	total := func(n int, unit string) string {
		if n <= 1 {
			return ""
		}
		return fmt.Sprintf("共 %d %s", n, unit)
	}
	// 保留原来的补充说明，同时让界面直接使用数量，不从中文文案反推数字。
	addCount := func(label, text string, n int, unit string) {
		d.Facts = append(d.Facts, activityFact{Label: label, Text: activityExcerptLine(text), Count: n, More: total(n, unit)})
	}
	addProgress := func(label, text string, done int, unit string, running bool) {
		if done == 0 && !running {
			return
		}
		more := total(done, unit)
		if running {
			more = "进行中"
		}
		d.Facts = append(d.Facts, activityFact{Label: label, Text: activityExcerptLine(text), Count: done, More: more})
	}
	if len(modes) > 0 {
		add("切换模式", strings.Join(modes, " → "), "")
	}
	if len(queries) > 0 || searchRunning {
		label := "搜索"
		if len(queries) > 0 && !freshSearch && !searchRunning {
			label = "复用搜索"
		}
		text := runningQuery
		if text == "" && len(queries) > 0 {
			text = queries[0]
		}
		addProgress(label, text, len(queries), "组", searchRunning)
	}
	if len(pages) > 0 || pageRunning {
		label := "阅读"
		if len(pages) > 0 && !freshPage && !pageRunning {
			label = "查看缓存"
		}
		location := runningPage
		if location == "" && len(pages) > 0 {
			var hosts []string
			for _, page := range pages {
				u, _ := url.Parse(page)
				host := strings.TrimPrefix(u.Host, "www.")
				if !slices.Contains(hosts, host) {
					hosts = append(hosts, host)
				}
			}
			first, _ := url.Parse(pages[0])
			location = strings.Join(hosts[:min(2, len(hosts))], "、")
			if len(pages) == 1 {
				// Keep page identifiers such as ?id=123; drop the scheme for display.
				location = hosts[0] + first.RequestURI()
			}
		}
		addProgress(label, location, len(pages), "个网页", pageRunning)
	}
	if len(d.Browser) > 0 {
		d.Facts = append(d.Facts, browserFacts(d.Browser)...)
	}
	addProgress("工作区", firstValue(wsRunningCommand, wsCommand), wsRunCount, "次", wsRunning)
	if len(wsImports) > 0 || wsImportRunning {
		text := wsRunningImport
		if text == "" && len(wsImports) > 0 {
			text = wsImports[0]
		}
		addProgress("导入文件", text, len(wsImports), "个", wsImportRunning)
	}
	if len(wsExports) > 0 || wsExportRunning {
		text := wsRunningExport
		if text == "" && len(wsExports) > 0 {
			text = wsExports[0]
		}
		addProgress("导出文件", text, len(wsExports), "个", wsExportRunning)
	}
	addProgress("核对材料", strings.Join(extRecallHints, "、"), extRecallCount, "次", extRecallRunning)
	addProgress("回顾", strings.Join(recallHints, "、"), recallCount, "次", recallRunning)
	addProgress("查找能力", firstValue(runningCapHint, strings.Join(capHints, "、")), capCount, "次", capRunning)
	addProgress("外部工具", strings.Join(mcpNames, "、"), mcpCount, "次", mcpRunning)
	addProgress("阅读技能", strings.Join(skillNames, "、"), skillCount, "次", skillRunning)
	addProgress("使用作品", strings.Join(appActions, "、"), appCount, "次", appRunning)
	if len(saves) > 0 {
		addCount("保存", saves[0], len(saves), "件")
	}
	for _, fact := range operations {
		// The title already covers this result when it has no further text.
		if fact.Text != "" || fact.More != "" || len(operations) > 1 || len(d.Messages) > 0 {
			d.Facts = append(d.Facts, fact)
		}
	}
	preview, question := latestBatchPreview(d.Messages)
	if question != nil {
		more := fmt.Sprintf("%d 个选项", len(question.Options))
		if preview == "" && len(d.Messages) > 1 {
			more += " · " + total(len(d.Messages), "条消息")
		}
		add("提问", question.Text, more)
	}
	replied := len(d.Messages) != 0 && d.SourceID != ""
	usedWorkspace := wsRunCount > 0 || wsRunning || len(wsExports) > 0 || wsExportRunning || len(wsImports) > 0 || wsImportRunning
	usedSearch := len(queries) > 0 || searchRunning
	usedRead := len(pages) > 0 || pageRunning
	switch {
	case d.Failed:
		d.Title = "行动失败"
		if len(d.Errors) > 0 {
			last := d.Errors[len(d.Errors)-1]
			d.Facts = append([]activityFact{{Label: "失败", Text: "统计输入用量时请求失败"}}, d.Facts...)
			// Keep the older activity's position; the failure may be days later.
			if at, err := time.Parse(time.RFC3339Nano, last.At); err == nil {
				d.Facts[0].At = at.Format(time.RFC3339Nano)
			}
		} else {
			reason := d.FailureReason
			if reason == "" && d.Work != nil {
				reason = d.Work.Result
			}
			add("失败", reason, "")
		}
	case question != nil:
		d.Title = "提问"
	case operation != "" && !(replied && (usedSearch || usedRead || usedWorkspace)):
		d.Title = operation
	case len(saves) > 0 && replied:
		d.Title = "保存作品并回复"
	case len(saves) > 0 && len(d.Messages) != 0:
		d.Title = "保存作品并发消息"
	case len(saves) > 0:
		d.Title = "保存作品"
	case usedSearch && replied:
		d.Title = "搜索并回复"
	case usedRead && replied:
		d.Title = "阅读并回复"
	case usedWorkspace && replied:
		d.Title = "使用工作区并回复"
	case usedSearch && len(d.Messages) != 0:
		d.Title = "搜索并发消息"
	case usedRead && len(d.Messages) != 0:
		d.Title = "阅读并发消息"
	case usedWorkspace && len(d.Messages) != 0:
		d.Title = "使用工作区并发消息"
	case usedSearch && usedRead:
		d.Title = "搜索与阅读"
	case usedRead:
		d.Title = "阅读网页"
	case usedSearch:
		d.Title = "搜索网页"
	case browsed && replied:
		d.Title = "浏览并回复"
	case browsed && len(d.Messages) != 0:
		d.Title = "浏览并发消息"
	case browsed:
		d.Title = "使用浏览器"
	case wsRunCount > 0 || wsRunning:
		d.Title = "使用工作区"
	case len(wsExports) > 0 || wsExportRunning:
		d.Title = "导出文件"
	case len(wsImports) > 0 || wsImportRunning:
		d.Title = "导入文件"
	case (extRecallCount > 0 || extRecallRunning) && replied:
		d.Title = "核对材料并回复"
	case extRecallCount > 0 || extRecallRunning:
		d.Title = "核对材料"
	case (recallCount > 0 || recallRunning) && replied:
		d.Title = "回顾并回复"
	case recallCount > 0 || recallRunning:
		d.Title = "回顾"
	case (capCount > 0 || capRunning) && replied:
		d.Title = "查找工具与技能并回复"
	case capCount > 0 || capRunning:
		d.Title = "查找工具与技能"
	case mcpCount > 0 || mcpRunning:
		d.Title = "调用外部工具"
	case skillCount > 0 || skillRunning:
		d.Title = "阅读技能"
	case appCount > 0 || appRunning:
		d.Title = "使用网页作品"
	case len(modes) > 0 && !replied && len(d.Messages) == 0:
		d.Title = "切换模式"
	case replied:
		d.Title = "回复消息"
	case len(d.Messages) != 0:
		d.Title = "发送消息"
	case haveNote || noteRunning:
		d.Title = "更新关于我"
		more := ""
		if noteRunning {
			more = "进行中"
		}
		noteText := firstValue(displayActivityText(firstValue(runningNote, note)), "更新对你的了解")
		add("关于我", noteText, more)
	}
	if noteRunning && d.Title != "更新关于我" {
		add("关于我", firstValue(displayActivityText(firstValue(runningNote, note)), "更新对你的了解"), "进行中")
	}
	// A delivered message stays visible even when this action also has search,
	// reading, or other outcomes on the same card.
	if preview != "" {
		label := "消息"
		if replied {
			label = "回复"
		}
		d.Facts = append(d.Facts, activityFact{Label: label, Text: activityExcerptLine(preview), More: total(len(d.Messages), "条"), MessageExcerpt: true})
	}
	if len(d.Messages) > 0 && len(failedSteps) > 0 {
		add("未完成", strings.Join(failedSteps, "、"), "")
	}
	if len(d.Errors) > 0 && !d.Failed && replied {
		d.Status = "曾中断 · 已回复"
	} else if replied && (usedSearch || usedRead || usedWorkspace) && d.Status == "" {
		d.Status = "已回复"
	} else if haveNote && d.Status == "" && d.Title != "更新关于我" {
		d.Status = "更新了关于我"
	}
	if haveNote && d.Title != "更新关于我" && d.Status != "更新了关于我" && !noteRunning {
		add("关于我", firstValue(displayActivityText(note), "更新对你的了解"), "")
	}
	if d.Title == "" {
		// Waiting, stopped or failed tool steps can be inspected without implying
		// that the model read a page, sent a message or changed a plan.
		for _, tool := range tools {
			if strings.Contains(","+listedActivityTools+",", ",'"+tool.Name+"',") && tool.Status != "succeeded" {
				d.Title = actionTitles[tool.Name]
				if d.Title == "" {
					d.Title = "行动记录"
				}
				if tool.Status == "failed" {
					d.Status = "未完成"
					d.Failed = true
				} else if tool.Status == "running" {
					d.Status = "进行中"
				} else {
					d.Status = "未完成"
				}
				if tool.Name == "browser" {
					step := browserActivity(tool)
					if step.Outcome != "" {
						d.Status = step.Outcome
					}
					break
				}
				var args activityArgs
				json.Unmarshal(tool.Arguments, &args)
				switch tool.Name {
				case "read_page":
					if u, err := url.Parse(args.URL); err == nil && u.Host != "" {
						add("网页", strings.TrimPrefix(u.Host, "www.")+u.RequestURI(), "")
					}
				case "search":
					add("搜索", args.Query, "")
				case "workspace", "run_command", "workspace_file":
					add("工作区", firstValue(args.Path, workspaceCommandSummary(args.Command, args.Environment)), "")
				case "external_recall":
					add("核对材料", s.externalRecallHint(args), "")
				case "recall":
					add("回顾", recallHint(args), "")
				case "switch_mode":
					add("切换模式", modeDisplayName(args.Mode), "")
				case "search_capabilities":
					add("查找能力", capabilitySearchHint(args), "")
				case "chat_card":
					add("互动卡片", firstValue(args.Text, args.Entry), "")
				default:
					add("内容", displayActivityText(args.Instruction), "")
				}
				break
			}
		}
	}
	return nil
}

func (a *API) activityEvents(keys []activityKey, detail bool) map[string][]observe.ActivityEvent {
	ids := make([]string, 0, len(keys))
	for _, k := range keys {
		if k.LocalWork {
			ids = append(ids, k.WorkID)
		}
	}
	events, err := a.engine.Observe.ActivityEvents(ids, detail)
	if err != nil {
		// Observation is optional. A temporarily unavailable log must not hide
		// messages, work statuses or tool receipts from the main database.
		return nil
	}
	grouped := make(map[string][]observe.ActivityEvent)
	for _, event := range events {
		grouped[event.WorkID] = append(grouped[event.WorkID], event)
	}
	return grouped
}

func (a *API) activityDeliveryJSON(c Conversation) string {
	// When observation is unavailable, actual messages still get a card and
	// persisted work IDs and delivery receipts continue to group them.
	deliveries, _ := a.engine.Observe.ActivityDeliveries(c.ID)
	return asJSON(deliveries)
}

func (a *API) activityPage(w http.ResponseWriter, r *http.Request) {
	s := a.engine.Store
	c, err := s.Conversation(r.PathValue("id"))
	if err != nil {
		respond(w, 404, map[string]string{"error": "聊天不存在"})
		return
	}
	var before activityKey
	if raw := r.URL.Query().Get("before"); raw != "" {
		parts := strings.Split(raw, "|")
		if len(parts) != 3 || parts[1] == "" {
			respond(w, 400, map[string]string{"error": "行动分页位置无效"})
			return
		}
		if _, err := time.Parse(time.RFC3339Nano, parts[0]); err != nil {
			respond(w, 400, map[string]string{"error": "行动分页位置无效"})
			return
		}
		before = activityKey{At: parts[0], WorkID: parts[1], Member: parts[2]}
	}

	deliveries := a.activityDeliveryJSON(c)
	active := a.activityActiveJSON(c)
	entries := []activityEntry{}
	next := ""
	for len(entries) <= activityPageSize {
		keys, err := s.activityKeys(c, before, "", activityPageSize+1, deliveries, active)
		if err != nil {
			a.fail(w, err)
			return
		}
		events := a.activityEvents(keys, false)
		for _, key := range keys {
			d, err := a.loadActivity(c, key, events[key.WorkID], false)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				a.fail(w, err)
				return
			}
			if d.Title == "" {
				continue
			}
			if len(entries) == activityPageSize {
				respond(w, 200, map[string]any{"entries": entries, "next": next})
				return
			}
			entries = append(entries, d.activityEntry)
			next = key.cursor()
		}
		if len(keys) < activityPageSize+1 {
			break
		}
		before = keys[len(keys)-1]
	}
	respond(w, 200, map[string]any{"entries": entries, "next": ""})
}

func (a *API) activityRecord(w http.ResponseWriter, r *http.Request) {
	c, err := a.engine.Store.Conversation(r.PathValue("id"))
	if err != nil {
		respond(w, 404, map[string]string{"error": "聊天不存在"})
		return
	}
	keys, err := a.engine.Store.activityKeys(c, activityKey{}, r.PathValue("work"), -1, a.activityDeliveryJSON(c), a.activityActiveJSON(c))
	if err != nil {
		a.fail(w, err)
		return
	}
	member := r.URL.Query().Get("member")
	if i := slices.IndexFunc(keys, func(k activityKey) bool { return k.Member == member }); i >= 0 {
		k := keys[i]
		d, err := a.loadActivity(c, k, a.activityEvents([]activityKey{k}, true)[k.WorkID], true)
		if errors.Is(err, sql.ErrNoRows) {
			respond(w, 404, map[string]string{"error": "行动记录不存在"})
			return
		}
		if err != nil {
			a.fail(w, err)
			return
		}
		if d.Title != "" {
			respond(w, 200, d)
			return
		}
	}
	respond(w, 404, map[string]string{"error": "行动记录不存在"})
}

// A chat notice is tied to the current incoming message. It opens the same
// history record as the feed, and disappears when a real reply is available.
func (a *API) replyFailureNotice(c Conversation, messages []Message, works []Work) (*activityEntry, error) {
	var latest Message
	for _, message := range messages {
		if message.AuthorID != "system" {
			latest = message
		}
	}
	if latest.AuthorID != "user" {
		return nil, nil
	}
	for _, work := range works {
		if work.SourceID != latest.ID || work.Status != "failed" || (work.Kind != "chat" && work.Kind != "followup") {
			continue
		}
		keys, err := a.engine.Store.activityKeys(c, activityKey{}, work.ID, -1, a.activityDeliveryJSON(c), "[]")
		if err != nil {
			return nil, err
		}
		var notice *activityEntry
		events := a.activityEvents(keys, false)[work.ID]
		for _, key := range keys {
			d, err := a.loadActivity(c, key, events, false)
			if err != nil {
				return nil, err
			}
			if len(d.Messages) != 0 {
				return nil, nil
			}
			if d.Failed && notice == nil {
				notice = &d.activityEntry
			}
		}
		return notice, nil
	}
	return nil, nil
}
