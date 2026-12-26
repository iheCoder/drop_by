package dropby

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
)

// 私聊分页先按“每通电话一条消息”取窗口，避免两小时的电话挤掉前后的文字。
// 中途收到的文字仍有独立的位置。工具和工作窗口不走这条过滤路径。
// 卡片使用第一条入库的原话作为固定锚点。较早发生、较晚到达的字幕只改变
// 卡片内部的时间线，不能让历史分页和引用跳转指向两张不同的卡。
const voiceAnchor = `SELECT first.message_id FROM voice_turns first WHERE first.call_id=t.call_id ORDER BY first.rowid LIMIT 1`
const voiceCardFilter = `AND NOT EXISTS(SELECT 1 FROM voice_turns t WHERE t.message_id=messages.id AND t.message_id<>(` + voiceAnchor + `))`

type voiceTime struct {
	Live     bool        `json:"live"`
	Started  string      `json:"started"`
	Duration int64       `json:"duration_ms"`
	Last     int64       `json:"last_seq"`
	Count    int         `json:"count"`
	Preview  []voiceTurn `json:"preview"`
	Target   string      `json:"target,omitempty"`
}

type voiceTurn struct {
	ID     string `json:"id"`
	Author string `json:"author_id"`
	Start  int64  `json:"start_ms"`
	Body   string `json:"body"`
}

func (s *Store) attachVoiceCards(messages []Message, anchor, target string) error {
	for i := range messages {
		m := &messages[i]
		if m.VoiceCall == 0 {
			continue
		}
		var card voiceTime
		if err := s.db.QueryRow(`SELECT v.state='live',v.started,v.duration_ms,count(*),max(m.seq) FROM voice_calls v
 JOIN voice_turns t ON t.call_id=v.id JOIN messages m ON m.id=t.message_id WHERE v.id=? GROUP BY v.id`, m.VoiceCall).Scan(&card.Live, &card.Started, &card.Duration, &card.Count, &card.Last); err != nil {
			return err
		}
		turns, err := s.voicePage(m.VoiceCall, card.Last, 0, 2)
		if err != nil {
			return err
		}
		card.Preview = turns
		if anchor == m.ID {
			card.Target = target
		}
		m.VoiceTime = &card
	}
	return nil
}

func (s *Store) voicePage(call, through int64, offset, limit int) ([]voiceTurn, error) {
	rows, err := s.db.Query(`SELECT m.id,m.author_id,t.start_ms,m.body FROM voice_turns t
 JOIN messages m ON m.id=t.message_id WHERE t.call_id=? AND (?=0 OR m.seq<=?) ORDER BY t.start_ms,t.rowid LIMIT ? OFFSET ?`, call, through, through, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []voiceTurn{}
	for rows.Next() {
		var t voiceTurn
		if err = rows.Scan(&t.ID, &t.Author, &t.Start, &t.Body); err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

// 阅读器首次取轻量时间索引和落点附近一页原话。搜索只返回命中发言的序号，
// 拖动、跳转和继续滚动按需取正文，不把整理稿或整场原文灌进聊天列表。
type voicePage struct {
	Live     bool        `json:"live"`
	Last     int64       `json:"last_seq,omitempty"`
	Duration int64       `json:"duration_ms,omitempty"`
	Offset   int         `json:"offset"`
	Turns    []voiceTurn `json:"turns"`
	Timeline [][4]int64  `json:"timeline,omitempty"`
	Replies  []string    `json:"replies,omitempty"`
}

func (a *API) voiceTranscript(w http.ResponseWriter, r *http.Request) {
	s := a.engine.Store
	call, _ := strconv.ParseInt(r.PathValue("call"), 10, 64)
	var live bool
	var duration int64
	if err := s.db.QueryRow("SELECT state='live',duration_ms FROM voice_calls WHERE id=? AND room=?", call, r.PathValue("id")).Scan(&live, &duration); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respond(w, 404, map[string]string{"error": "找不到这通电话"})
		} else {
			a.fail(w, err)
		}
		return
	}
	q := r.URL.Query()
	// 同一份时间轴下搜索和翻页限于当时已写入的原话。迟到的片段可能插在
	// 中间，只在重新取索引时一起切换，避免序号变动而跳向另一句话。
	through, _ := strconv.ParseInt(q.Get("through"), 10, 64)
	if term := q.Get("q"); term != "" {
		rows, err := s.db.Query(`SELECT n FROM (SELECT row_number() OVER (ORDER BY t.start_ms,t.rowid)-1 n,m.body
 FROM voice_turns t JOIN messages m ON m.id=t.message_id WHERE t.call_id=? AND (?=0 OR m.seq<=?)) WHERE instr(lower(body),lower(?))>0 ORDER BY n`, call, through, through, term)
		if err != nil {
			a.fail(w, err)
			return
		}
		defer rows.Close()
		matches := []int{}
		for rows.Next() {
			var n int
			if err = rows.Scan(&n); err != nil {
				a.fail(w, err)
				return
			}
			matches = append(matches, n)
		}
		if err = rows.Err(); err != nil {
			a.fail(w, err)
			return
		}
		respond(w, 200, matches)
		return
	}
	const size = 48
	page := voicePage{Live: live}
	offset, _ := strconv.Atoi(q.Get("offset"))
	page.Offset = max(0, offset)
	if q.Has("index") {
		page.Duration = duration
		rows, err := s.db.Query(`SELECT t.message_id,t.start_ms,t.end_ms,m.author_id='user',m.seq FROM voice_turns t JOIN messages m ON m.id=t.message_id
 WHERE t.call_id=? ORDER BY t.start_ms,t.rowid`, call)
		if err != nil {
			a.fail(w, err)
			return
		}
		defer rows.Close()
		target := q.Get("message")
		for rows.Next() {
			var id string
			// 序号只标识同一句发言。补到更早的片段后，时间轴的行号会改变。
			var entry [4]int64
			if err = rows.Scan(&id, &entry[0], &entry[1], &entry[2], &entry[3]); err != nil {
				a.fail(w, err)
				return
			}
			if id == target {
				page.Offset = max(0, len(page.Timeline)-size/2)
			}
			page.Last = max(page.Last, entry[3])
			page.Timeline = append(page.Timeline, entry)
		}
		if err = rows.Err(); err != nil {
			a.fail(w, err)
			return
		}
		rows.Close()
		through = page.Last
		if !live {
			// 语音连接接收内容不等于本人听完。另存可展开的答复，绝不冒充实际说过的话。
			replies, err := s.db.Query(`SELECT r.body FROM voice_replies r JOIN voice_requests q ON q.work_id=r.request_id
 WHERE q.call_id=? AND NOT r.call_only AND r.delivery IN ('voice','detail') ORDER BY r.rowid`, call)
			if err != nil {
				a.fail(w, err)
				return
			}
			defer replies.Close()
			for replies.Next() {
				var body string
				if err = replies.Scan(&body); err != nil {
					a.fail(w, err)
					return
				}
				page.Replies = append(page.Replies, body)
			}
			if err = replies.Err(); err != nil {
				a.fail(w, err)
				return
			}
			replies.Close()
		}
	}
	turns, err := s.voicePage(call, through, page.Offset, size)
	if err != nil {
		a.fail(w, err)
		return
	}
	page.Turns = turns
	respond(w, 200, page)
}
