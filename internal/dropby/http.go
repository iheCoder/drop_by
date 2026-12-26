package dropby

import (
	"bytes"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed web/*
var webFiles embed.FS

type API struct{ engine *Engine }

func NewHandler(engine *Engine) http.Handler {
	a := &API{engine: engine}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", a.state)
	mux.HandleFunc("GET /api/user-state", a.userState)
	mux.HandleFunc("POST /api/user-state", a.userState)
	mux.HandleFunc("GET /api/market", a.market)
	mux.HandleFunc("GET /api/market/description", a.marketDescription)
	mux.HandleFunc("GET /api/installations", a.installations)
	mux.HandleFunc("POST /api/install", a.install)
	mux.HandleFunc("PATCH /api/managed-environments/{name}", a.changeManaged)
	mux.HandleFunc("DELETE /api/managed-environments/{name}", a.changeManaged)
	mux.HandleFunc("PATCH /api/managed-mcp/{name}", a.changeManaged)
	mux.HandleFunc("DELETE /api/managed-mcp/{name}", a.changeManaged)
	mux.HandleFunc("GET /api/capabilities", a.capabilities)
	mux.HandleFunc("POST /api/skills/upload", a.uploadSkill)
	mux.HandleFunc("POST /api/skills", a.changeSkill)
	mux.HandleFunc("PATCH /api/skills/{name}", a.changeSkill)
	mux.HandleFunc("DELETE /api/skills/{name}", a.changeSkill)
	mux.HandleFunc("POST /api/whiteboards", a.whiteboards)
	mux.HandleFunc("GET /api/search", a.search)
	mux.HandleFunc("POST /api/link-preview", previewLink)
	mux.HandleFunc("GET /api/usage", a.usageDetails)
	mux.HandleFunc("GET /api/usage/scope", a.usageScope)
	mux.HandleFunc("PATCH /api/profile", a.userProfile)
	mux.HandleFunc("GET /api/profile/understanding", a.userUnderstandingList)
	mux.HandleFunc("GET /api/profile/understanding/{id}/sources", a.userUnderstandingSources)
	mux.HandleFunc("POST /api/profile/understanding", a.addUserUnderstanding)
	mux.HandleFunc("PATCH /api/profile/understanding/{id}", a.editUserUnderstanding)
	mux.HandleFunc("DELETE /api/profile/understanding/{id}", a.forgetUserUnderstanding)
	mux.HandleFunc("PATCH /api/budget", a.updateBudget)
	mux.HandleFunc("PATCH /api/conversations/{id}", a.updateGroup)
	mux.HandleFunc("PATCH /api/conversations/{id}/archive", a.archiveGroup)
	mux.HandleFunc("POST /api/member-questions", a.questions)
	mux.HandleFunc("POST /api/members", a.createMember)
	mux.HandleFunc("PATCH /api/members/{id}", a.updateMember)
	mux.HandleFunc("GET /api/members/{id}/memories", a.memberMemories)
	mux.HandleFunc("GET /api/members/{id}/memories/{memory}", a.memberMemory)
	mux.HandleFunc("GET /api/members/{id}/profile-history", a.profileHistory)
	mux.HandleFunc("POST /api/members/{id}/question", a.memberQuestion)
	mux.HandleFunc("POST /api/members/{id}/preferences", a.preferences)
	mux.HandleFunc("POST /api/conversations", a.createConversation)
	mux.HandleFunc("GET /api/conversations/{id}", a.conversation)
	mux.HandleFunc("GET /api/conversations/{id}/latest", a.latestMessage)
	mux.HandleFunc("GET /api/conversations/{id}/activity", a.activityPage)
	mux.HandleFunc("GET /api/conversations/{id}/activity/{work}", a.activityRecord)
	mux.HandleFunc("POST /api/conversations/{id}/voice", a.voiceCall)
	mux.HandleFunc("POST /api/conversations/{id}/voice/{call}/reading", a.voiceReading)
	mux.HandleFunc("GET /api/conversations/{id}/voice/{call}", a.voiceTranscript)
	mux.HandleFunc("POST /api/conversations/{id}/messages", a.sendMessage)
	mux.HandleFunc("GET /api/conversations/{id}/messages", a.messageHistory)
	mux.HandleFunc("PUT /api/conversations/{id}/messages/{message}/card-entry", a.cardEntry)
	mux.HandleFunc("GET /api/conversations/{id}/messages/{message}/images/{position}", a.messageImage)
	mux.HandleFunc("GET /api/chat-images/{message}/{position}", a.messageImage)
	mux.HandleFunc("GET /api/generated-images/{run}/{position}", a.generatedImage)
	mux.HandleFunc("GET /api/workspace-files/{id}", a.downloadWorkspaceFile)
	mux.HandleFunc("GET /api/chat-media/{kind}/{message}/{position}", a.messageMedia)
	mux.HandleFunc("PUT /api/conversations/{id}/messages/{message}/reaction", a.messageReaction)
	mux.HandleFunc("GET /api/conversations/{id}/reactions", a.conversationReactions)
	mux.HandleFunc("GET /api/artifacts/{id}", a.artifact)
	mux.HandleFunc("POST /api/conversations/{room}/artifacts/{id}", a.editArtifact)
	mux.HandleFunc("POST /api/artifacts/{id}/app", a.artifactApp)
	mux.HandleFunc("GET /api/artifacts/{id}/preview", a.artifactPreview)
	mux.HandleFunc("GET /api/artifacts/{id}/download", a.artifactDownload)
	mux.HandleFunc("GET /api/tool-runs/{id}", a.toolRun)
	mux.HandleFunc("GET /api/events", a.events)
	mux.HandleFunc("POST /api/work/{id}/resume", a.resumeWork)
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	root, _ := fs.Sub(webFiles, "web")
	mux.Handle("GET /", http.FileServer(http.FS(root)))
	return localOnly(mux)
}

func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 回环监听外，再检查 Host 和 Origin，阻止其他网站借用户浏览器调用本机 API。
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != "localhost" && (net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback()) {
			http.Error(w, "仅允许本机访问", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host != r.Host || (u.Scheme != "http" && u.Scheme != "https") {
				http.Error(w, "不允许跨站请求", http.StatusForbidden)
				return
			}
		}
		contentType := r.Header.Get("Content-Type")
		roomPath, isRoom := strings.CutPrefix(r.URL.Path, "/api/conversations/")
		parts := strings.Split(roomPath, "/")
		message := isRoom && len(parts) == 2 && parts[0] != "" && parts[1] == "messages"
		upload := r.Method == "POST" && (message || r.URL.Path == "/api/skills/upload") && strings.HasPrefix(contentType, "multipart/form-data;")
		if r.Method != "GET" && r.Method != "HEAD" && !strings.HasPrefix(contentType, "application/json") && !upload {
			http.Error(w, "需要 JSON 请求", http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https: http:; media-src 'self' https: http:; frame-src 'self' https://www.youtube.com; connect-src 'self' https: http:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func readBody(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 100<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		respond(w, 400, map[string]string{"error": "请求内容无效或超过大小限制"})
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		respond(w, 400, map[string]string{"error": "请求只能包含一个 JSON 对象"})
		return false
	}
	return true
}
func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
func (a *API) fail(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	if errors.Is(err, ErrBudget) {
		status = http.StatusTooManyRequests
	}
	slog.Warn("请求未完成", "error", err)
	respond(w, status, map[string]string{"error": err.Error()})
}

func (a *API) state(w http.ResponseWriter, r *http.Request) {
	members, err := a.engine.Store.Members()
	if err != nil {
		a.fail(w, err)
		return
	}
	rooms, err := a.engine.Store.Conversations()
	if err != nil {
		a.fail(w, err)
		return
	}
	usage, err := a.engine.Store.Usage()
	if err != nil {
		a.fail(w, err)
		return
	}
	a.engine.mu.Lock()
	active := []string{}
	for id := range a.engine.running {
		if !strings.HasPrefix(id, "member:") {
			active = append(active, id)
		}
	}
	a.engine.mu.Unlock()
	profile, err := a.engine.Store.UserProfile()
	if err != nil {
		a.fail(w, err)
		return
	}
	focus, err := a.engine.Store.personalFocuses()
	if err != nil {
		a.fail(w, err)
		return
	}
	limit, source, err := budgetLimit(a.engine.Store.db, a.engine.Config, time.Now())
	if err != nil {
		a.fail(w, err)
		return
	}
	blocked, err := a.engine.Store.budgetBlocked(a.engine.Config, usage)
	if err != nil {
		a.fail(w, err)
		return
	}
	respond(w, 200, map[string]any{"profile": profile, "personal_focus": focus, "budget_blocked": blocked, "members": members, "conversations": rooms, "active_rooms": active, "activities": a.engine.currentActivities(), "usage": usage, "voice_connect_ms": a.engine.Config.Voice.connectTimeout().Milliseconds(), "model_ready": a.engine.Config.ModelReady(), "search_ready": a.engine.Config.SearchReady(), "fetch_ready": a.engine.Config.fetchReady(), "model": a.engine.Config.Models.Scenes[sceneResearch].Model, "chat_model": a.engine.Config.ChatModelName(), "weekly_budget_micros": limit, "budget_source": source, "weekly_budget_options": weeklyBudgetStops(), "explore_interval_minutes": int(a.engine.Config.ExploreInterval.Minutes()), "reaction_palette": reactionPalette})
}
func (a *API) questions(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Direction string `json:"direction"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if len([]rune(in.Direction)) > 2000 {
		respond(w, 400, map[string]string{"error": "偏好描述不超过 2000 字"})
		return
	}
	questions, err := CreateQuestions(r.Context(), a.engine.Model, in.Direction)
	if err != nil {
		a.fail(w, err)
		return
	}
	respond(w, 200, map[string]any{"questions": questions})
}
func (a *API) createMember(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string     `json:"name"`
		Direction  string     `json:"direction"`
		Color      string     `json:"color"`
		Avatar     string     `json:"avatar"`
		AvatarIcon string     `json:"avatar_icon"`
		Questions  []Question `json:"questions"`
		Answers    []string   `json:"answers"`
	}
	if !readBody(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Direction = strings.TrimSpace(in.Direction)
	if in.Name == "" || len([]rune(in.Name)) > 24 || len([]rune(in.Direction)) > 2000 || len(in.Questions) > 5 || len(in.Answers) != len(in.Questions) {
		respond(w, 400, map[string]string{"error": "请填写 1 到 24 个字的名字，其他信息可以稍后再补充"})
		return
	}
	if err := validateAvatar(in.Avatar); err != nil {
		respond(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if in.AvatarIcon != "" && !contains(avatarIcons, in.AvatarIcon) {
		respond(w, 400, map[string]string{"error": "请选择已有头像图案"})
		return
	}
	if in.AvatarIcon == "" {
		in.AvatarIcon = "cat"
	}
	for _, answer := range in.Answers {
		if len([]rune(answer)) > 2000 {
			respond(w, 400, map[string]string{"error": "每个回答不超过 2000 字，也可以跳过"})
			return
		}
	}
	if !contains([]string{"jade", "apricot", "blue", "rose", "violet", "moss"}, in.Color) {
		in.Color = "jade"
	}
	// 只填名字也生成具体起点。模型成功后一次保存；重开资料、换群与重启不再生成。
	// 工具是产品能力，生成性格不同时替成员改变工具配置。
	m := Member{ID: a.engine.Store.ids.New("member"), Name: in.Name, Direction: in.Direction, Color: in.Color, Avatar: in.Avatar, AvatarIcon: in.AvatarIcon, CreatedAt: now(), Questions: in.Questions, Answers: in.Answers, Tools: defaultMemberTools()}
	var err error
	m, err = generateMemberProfile(r.Context(), a.engine.Model, m)
	if err != nil {
		a.fail(w, err)
		return
	}
	rhythm, err := proposeWakeRhythm(r.Context(), a.engine.Model, m)
	if err != nil {
		a.fail(w, err)
		return
	}
	if err := a.engine.Store.AddMemberAndRhythm(m, rhythm); err != nil {
		a.fail(w, err)
		return
	}
	a.engine.Hub.Publish("")
	respond(w, 201, m)
}

// 头像只允许小型本地栅格图片，避免远程追踪地址或可执行的 SVG 混入聊天。
func validateAvatar(raw string) error {
	if raw == "" {
		return nil
	}
	prefix, encoded, ok := strings.Cut(raw, ",")
	if !ok || (prefix != "data:image/png;base64" && prefix != "data:image/jpeg;base64") {
		return fmt.Errorf("头像请使用 PNG 或 JPEG 图片")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) > 64<<10 {
		return fmt.Errorf("头像图片过大或无效")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "png" && format != "jpeg") || cfg.Width > 512 || cfg.Height > 512 {
		return fmt.Errorf("头像需要是有效的小尺寸图片")
	}
	return nil
}

func (a *API) preferences(w http.ResponseWriter, r *http.Request) {
	m, err := a.engine.Store.Member(r.PathValue("id"))
	if err != nil {
		respond(w, 404, map[string]string{"error": "成员不存在"})
		return
	}
	var in struct {
		Question Question `json:"question"`
		Answer   string   `json:"answer"`
	}
	if !readBody(w, r, &in) {
		return
	}
	in.Answer = strings.TrimSpace(in.Answer)
	if in.Answer == "" {
		respond(w, 200, m)
		return
	} // 跳过不修改身份，不触发模型。
	if len([]rune(in.Answer)) > 2000 || len([]rune(in.Question.Text)) > 500 || len(in.Question.Options) > 6 {
		respond(w, 400, map[string]string{"error": "偏好内容过长"})
		return
	}
	before := m
	m.Questions = []Question{in.Question}
	m.Answers = []string{in.Answer}
	previousRevision := before.ProfileRevision
	// 旧 profile 一并交给模型，只合并这次明确提供的偏好，保留同一身份及经历。
	m, err = CompleteMember(r.Context(), a.engine.Model, m)
	if err != nil {
		a.fail(w, err)
		return
	}
	fresh, err := a.engine.Store.Member(before.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	if fresh.ProfileRevision != previousRevision {
		respond(w, http.StatusConflict, map[string]string{"error": "人物说明刚刚已修改，请基于最新说明继续聊偏好"})
		return
	}
	var patch wakePatch
	adjust := false
	if fresh.Profile != m.Profile || !slices.Equal(fresh.DomainProfiles, m.DomainProfiles) {
		rhythm, rhythmErr := a.engine.Store.WakeRhythm(fresh.ID)
		if rhythmErr != nil {
			a.fail(w, rhythmErr)
			return
		}
		note := strings.TrimSpace(in.Question.Text)
		if note != "" {
			note += "\n"
		}
		note += in.Answer
		patch, adjust, err = judgeWakeRhythm(r.Context(), a.engine.Model, fresh, m, note, rhythm)
		if err != nil {
			a.fail(w, err)
			return
		}
	}
	// 兼容旧界面的接口也不能整份覆盖等待期间的新名字和头像。人物说明已被显式
	// 修改时拒绝迟到的合并结果，避免旧问题答案悄悄撤销刚保存的新设定。
	tx, err := a.engine.Store.db.Begin()
	if err != nil {
		a.fail(w, err)
		return
	}
	defer tx.Rollback()
	var raw string
	if err = tx.QueryRow(`SELECT data FROM members WHERE id=?`, m.ID).Scan(&raw); err != nil {
		a.fail(w, err)
		return
	}
	var current Member
	if err = json.Unmarshal([]byte(raw), &current); err != nil {
		a.fail(w, err)
		return
	}
	if current.ProfileRevision != previousRevision {
		respond(w, http.StatusConflict, map[string]string{"error": "人物说明刚刚已修改，请基于最新说明继续聊偏好"})
		return
	}
	changed, err := setMemberProfile(tx, &current, m.Profile, m.DomainProfiles, "answer", "回答「"+in.Question.Text+"」："+in.Answer, nil)
	if err != nil {
		a.fail(w, err)
		return
	}
	if changed && adjust {
		if err = applyWakeDecision(tx, current.ID, patch); err != nil {
			a.fail(w, err)
			return
		}
	}
	current.Questions, current.Answers = m.Questions, m.Answers
	if _, err = tx.Exec(`UPDATE members SET data=? WHERE id=?`, asJSON(current), current.ID); err != nil {
		a.fail(w, err)
		return
	}
	if changed {
		if _, err = tx.Exec(`UPDATE conversations SET revision=revision+1 WHERE id IN (SELECT conversation_id FROM participants WHERE member_id=?)`, current.ID); err != nil {
			a.fail(w, err)
			return
		}
		if err = markIdentityRetry(tx, current.ID, ""); err != nil {
			a.fail(w, err)
			return
		}
	}
	if err = tx.Commit(); err != nil {
		a.fail(w, err)
		return
	}
	a.engine.Hub.Publish("")
	respond(w, 200, current)
}

func (a *API) createConversation(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string   `json:"name"`
		Avatar    string   `json:"avatar"`
		Kind      string   `json:"kind"`
		MemberIDs []string `json:"member_ids"`
	}
	if !readBody(w, r, &in) {
		return
	}
	if in.Kind != "group" && in.Kind != "direct" {
		respond(w, 400, map[string]string{"error": "聊天类型无效"})
		return
	}
	if len(in.MemberIDs) == 0 || len(in.MemberIDs) > 12 || (in.Kind == "direct" && len(in.MemberIDs) != 1) {
		respond(w, 400, map[string]string{"error": "请为群选择 1 到 12 位成员，私聊只选择一位"})
		return
	}
	seen := map[string]bool{}
	for _, id := range in.MemberIDs {
		if seen[id] {
			respond(w, 400, map[string]string{"error": "成员不能重复"})
			return
		}
		seen[id] = true
		m, err := a.engine.Store.Member(id)
		if err != nil {
			respond(w, 400, map[string]string{"error": "所选成员不存在"})
			return
		}
		if in.Kind == "direct" {
			in.Name = m.Name
		}
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		in.Name = "随便聊聊"
	}
	if len([]rune(in.Name)) > 120 {
		respond(w, 400, map[string]string{"error": "聊天名称太长"})
		return
	}
	if err := validateAvatar(in.Avatar); err != nil {
		respond(w, 400, map[string]string{"error": err.Error()})
		return
	}
	c, err := a.engine.Store.CreateConversation(in.Name, in.Kind, in.MemberIDs, a.engine.Config.ExploreInterval, in.Avatar)
	if err != nil {
		a.fail(w, err)
		return
	}
	if err = a.engine.Store.EnsureWelcome(c); err != nil && !errors.Is(err, ErrStale) {
		a.fail(w, err)
		return
	}
	a.engine.Hub.Publish(c.ID)
	respond(w, 201, c)
}
func (a *API) latestMessage(w http.ResponseWriter, r *http.Request) {
	// 补查只读取消息编号，跳过聊天正文、活动和其他会话。
	seq, err := a.engine.Store.latestMessageSeq(r.Context(), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		respond(w, http.StatusNotFound, map[string]string{"error": "聊天不存在"})
		return
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	respond(w, http.StatusOK, map[string]int64{"last_seq": seq})
}

type chatMessagePage struct {
	Messages   []Message `json:"messages"`
	HasEarlier bool      `json:"has_earlier"`
	HasLater   bool      `json:"has_later,omitempty"`
}

// 预览与正式打开共用同一条定位路径。搜索结果给的是稳定消息 ID，进入聊天后
// 才从它两侧的真实序号取相邻消息，避免别的群的消息或隐藏记录挤占页数。
func (a *API) readMessagePage(w http.ResponseWriter, r *http.Request, room string) (chatMessagePage, bool) {
	const pageSize = 60
	store := a.engine.Store
	query := r.URL.Query()
	around := query.Get("around")
	before, _ := strconv.ParseInt(query.Get("before"), 10, 64)
	after, _ := strconv.ParseInt(query.Get("after"), 10, 64)
	page := chatMessagePage{Messages: []Message{}}
	var earlierLimit, laterLimit int
	switch {
	case around != "":
		err := store.db.QueryRowContext(r.Context(), `SELECT m.seq,m.id FROM messages m WHERE m.conversation_id=? AND m.id=coalesce(
 (SELECT (`+voiceAnchor+`) FROM voice_turns t WHERE t.message_id=?),?)`, room, around, around).Scan(&before, &around)
		if errors.Is(err, sql.ErrNoRows) {
			respond(w, http.StatusNotFound, map[string]string{"error": "这条消息已无法找到。"})
			return page, false
		}
		if err != nil {
			a.fail(w, err)
			return page, false
		}
		// 向前读严格早于目标的消息，向后读包含目标本身。每侧多取一条判断翻页。
		after = before - 1
		earlierLimit, laterLimit = pageSize/2, pageSize/2+1
	case after > 0:
		laterLimit = pageSize
	default:
		earlierLimit = pageSize
	}

	if earlierLimit > 0 {
		if before <= 0 {
			before = math.MaxInt64
		}
		earlier, err := store.queryChatPage(room, 0, before, earlierLimit+1, false, true)
		if err != nil {
			a.fail(w, err)
			return page, false
		}
		page.HasEarlier = len(earlier) > earlierLimit
		if page.HasEarlier {
			earlier = earlier[1:] // 查询以正序返回，最早的一条属于下一页。
		}
		page.Messages = earlier
	}
	if laterLimit > 0 {
		later, err := store.queryChatPage(room, after, math.MaxInt64, laterLimit+1, true, true)
		if err != nil {
			a.fail(w, err)
			return page, false
		}
		// 旧额度提示等不在聊天中显示的记录也不能成为跳转目标。
		if around != "" && (len(later) == 0 || later[0].ID != around) {
			respond(w, http.StatusNotFound, map[string]string{"error": "这条消息已无法找到。"})
			return page, false
		}
		page.HasLater = len(later) > laterLimit
		if page.HasLater {
			later = later[:laterLimit]
		}
		page.Messages = append(page.Messages, later...)
	}
	if err := store.attachVoiceCards(page.Messages, around, query.Get("around")); err != nil {
		a.fail(w, err)
		return page, false
	}
	restoreVotedCards(page.Messages, "user")
	return page, true
}

func (a *API) messageHistory(w http.ResponseWriter, r *http.Request) {
	room := r.PathValue("id")
	var exists bool
	if err := a.engine.Store.db.QueryRow("SELECT EXISTS(SELECT 1 FROM conversations WHERE id=?)", room).Scan(&exists); err != nil {
		a.fail(w, err)
		return
	}
	if !exists {
		respond(w, 404, map[string]string{"error": "聊天不存在"})
		return
	}
	if page, ok := a.readMessagePage(w, r, room); ok {
		respond(w, 200, page)
	}
}

func (a *API) conversation(w http.ResponseWriter, r *http.Request) {
	c, err := a.engine.Store.Conversation(r.PathValue("id"))
	if err != nil {
		respond(w, 404, map[string]string{"error": "聊天不存在"})
		return
	}
	page, ok := a.readMessagePage(w, r, c.ID)
	if !ok {
		return
	}
	messages := page.Messages
	jobs, err := a.engine.Store.Works(c.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	artifacts, err := a.engine.Store.Artifacts(c.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	decisions, err := a.engine.Store.Participations(c.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	plans, err := a.engine.Store.activityPlans(c)
	if err != nil {
		a.fail(w, err)
		return
	}
	runs := []ToolRun{}
	if r.URL.Query().Get("activity") != "paged" {
		runs, err = a.engine.Store.ToolRuns(c.ID, "")
		if err != nil {
			a.fail(w, err)
			return
		}
		personalJobs, err := a.engine.Store.personalWorks(c.MemberIDs)
		if err != nil {
			a.fail(w, err)
			return
		}
		jobs = append(jobs, personalJobs...)
		for _, id := range c.MemberIDs {
			personalRuns, err := a.engine.Store.personalToolRuns(id)
			if err != nil {
				a.fail(w, err)
				return
			}
			runs = append(runs, personalRuns...)
		}
		// 展示文案从真实记录派生；执行指令和工具成功不能直接当作用户进度。
		// 完整结果仍按 ID 打开，避免 SSE 每次刷新重传网页或作品正文。
		for i := range jobs {
			display, err := a.engine.Store.workSummary(jobs[i])
			if err != nil {
				a.fail(w, err)
				return
			}
			jobs[i].Display = &display
		}
		for i := range runs {
			display, err := a.engine.Store.actionSummary(runs[i])
			if err != nil {
				a.fail(w, err)
				return
			}
			runs[i].Display = &display
			runs[i].Result = ""
		}
	}
	memberStates, err := a.engine.Store.MemberStates(c.ID)
	if err != nil {
		a.fail(w, err)
		return
	}
	rhythms := map[string]wakeView{}
	for _, id := range c.MemberIDs {
		rhythm, err := a.engine.Store.WakeRhythm(id)
		if err != nil {
			a.fail(w, err)
			return
		}
		rhythms[id] = rhythm.view(time.Now())
	}
	var replyNotice *activityEntry
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	if before == 0 && !page.HasLater && r.URL.Query().Get("activity") == "paged" {
		replyNotice, err = a.replyFailureNotice(c, messages, jobs)
		if err != nil {
			a.fail(w, err)
			return
		}
	}
	data := map[string]any{"reply_notice": replyNotice, "conversation": c, "messages": messages, "work": jobs, "plans": plans, "artifacts": artifacts, "participation": decisions, "tool_runs": runs, "member_states": memberStates, "wake_rhythms": rhythms, "has_earlier": page.HasEarlier, "has_later": page.HasLater}
	if from, _ := strconv.ParseInt(r.URL.Query().Get("cards_from"), 10, 64); from > 0 && len(messages) > 0 && from < messages[0].Seq {
		// 网页已上翻到旧卡。只补这些卡对真人可见的最新状态，不重传旧页正文。
		cards, err := a.engine.Store.visibleCards(c.ID, from, messages[0].Seq)
		if err != nil {
			a.fail(w, err)
			return
		}
		data["historical_cards"] = cards
	}
	respond(w, 200, data)
}

func (a *API) sendMessage(w http.ResponseWriter, r *http.Request) {
	c, err := a.engine.Store.Conversation(r.PathValue("id"))
	if err != nil {
		respond(w, 404, map[string]string{"error": "聊天不存在"})
		return
	}
	if c.Archived() {
		respond(w, http.StatusConflict, map[string]string{"error": "此群聊已归档，请先取消归档后再发消息"})
		return
	}
	var in incomingChatMessage
	defer func() {
		if r.MultipartForm != nil {
			r.MultipartForm.RemoveAll()
		}
	}()
	if !readIncomingChatMessage(w, r, &in) {
		return
	}
	in.Body = strings.TrimSpace(in.Body)
	if (in.Body == "" && len(in.Images) == 0 && len(in.Media) == 0 && in.ArtifactQuote == nil && len(in.Whiteboards) == 0) || len([]rune(in.Body)) > 8000 {
		respond(w, 400, map[string]string{"error": "请输入消息或添加附件，正文最多 8000 字"})
		return
	}
	for _, id := range in.Mentions {
		if !contains(c.MemberIDs, id) {
			respond(w, 400, map[string]string{"error": "只能 @ 当前聊天中的成员"})
			return
		}
	}
	// 人在阅读器里选定具体版本才会带上引用。标题以该版原件为准，
	// 摘录是人实际选择的文字，与评论、图片和消息回复一起进入同一事务。
	if q := in.ArtifactQuote; q != nil {
		var source string
		err := a.engine.Store.db.QueryRow(`SELECT title, CASE WHEN ? AND format='markdown' THEN content ELSE '' END
			FROM artifacts WHERE id=? AND version=?`, q.Source != nil, q.ArtifactID, q.Version).Scan(&q.Title, &source)
		if err == sql.ErrNoRows {
			respond(w, 400, map[string]string{"error": "引用的成果版本不存在"})
			return
		}
		if err != nil {
			a.fail(w, err)
			return
		}
		q.bindSource(source)
	}
	m := Message{ID: a.engine.Store.ids.New("msg"), ConversationID: c.ID, AuthorID: "user", Body: in.Body, ReplyTo: in.ReplyTo, Mentions: in.Mentions, CreatedAt: now(), Images: in.Images, Media: in.Media, imageData: in.imageData, ArtifactQuote: in.ArtifactQuote, Whiteboards: boardReferences(in.Whiteboards)}
	m.setAttachmentURLs()
	if draft := in.Card; draft != nil {
		m.Card, err = newChatCard(draft.Kind, m.Body, draft.Options, draft.Reveal)
		if err != nil {
			respond(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if entry := strings.TrimSpace(draft.FirstEntry); draft.Kind == "chain" && entry != "" {
			m.Card.Entries = []CardEntry{{ActorID: m.AuthorID, Text: entry}}
		}
	}
	// 标题、卡片、首条接龙和唤醒成员的工作一起提交；中途失败不会发出空卡。
	if err = a.engine.Submit(m); err != nil {
		if errors.Is(err, errGroupArchived) {
			respond(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		if errors.Is(err, errBoardQuote) {
			respond(w, 400, map[string]string{"error": err.Error()})
			return
		}
		a.fail(w, err)
		return
	}
	respond(w, 201, m)
}
func (a *API) artifact(w http.ResponseWriter, r *http.Request) {
	versions, err := a.engine.Store.artifactHistory(r.URL.Query().Get("room"), r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	if len(versions) == 0 {
		respond(w, 404, map[string]string{"error": "成果不存在"})
		return
	}
	if r.URL.Query().Get("download") == "1" {
		// 保留旧下载地址；类型和版本选择使用统一的下载逻辑。
		a.artifactDownload(w, r)
		return
	}
	respond(w, 200, map[string]any{"versions": versions})
}
func (a *API) toolRun(w http.ResponseWriter, r *http.Request) {
	var run ToolRun
	var args string
	err := a.engine.Store.db.QueryRow(`SELECT id,work_id,conversation_id,member_id,name,arguments,result,status,created_at,reread_at FROM tool_runs WHERE id=?`, r.PathValue("id")).Scan(&run.ID, &run.WorkID, &run.ConversationID, &run.MemberID, &run.Name, &args, &run.Result, &run.Status, &run.CreatedAt, &run.RereadAt)
	if err != nil {
		respond(w, 404, map[string]string{"error": "行动记录不存在"})
		return
	}
	run.Arguments = json.RawMessage(args)
	display, err := a.engine.Store.actionSummary(run)
	if err != nil {
		a.fail(w, err)
		return
	}
	run.Display = &display
	respond(w, 200, run)
}
func (a *API) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "无法建立消息连接", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	stream, closeStream := a.engine.Hub.Subscribe()
	defer closeStream()
	// 已读变化只更新各端的提示，不唤醒群聊、语音和正在执行的工作。
	progress, closeProgress := a.engine.Hub.subscribe(a.engine.Hub.userState)
	defer closeProgress()
	apps, closeApps := a.engine.Hub.subscribe(a.engine.Hub.apps)
	defer closeApps()
	reactions, closeReactions := a.engine.Hub.SubscribeReactions()
	defer closeReactions()
	boards, closeBoards := a.engine.Hub.subscribe(a.engine.Hub.boards)
	defer closeBoards()
	// 活动更新不触发聊天重载或群聊调度。新连接和丢失中间通知的慢客户端都读取完整当前状态。
	presence, closePresence := a.engine.Hub.subscribe(a.engine.Hub.presence)
	defer closePresence()
	writePresence := func() { fmt.Fprintf(w, "event: presence\ndata: %s\n\n", asJSON(a.engine.currentActivities())) }
	io.WriteString(w, "retry: 2000\nevent: ready\ndata: {}\n\n")
	writePresence()
	flusher.Flush()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case room := <-stream:
			fmt.Fprintf(w, "event: change\ndata: %s\n\n", asJSON(map[string]string{"conversation_id": room}))
			flusher.Flush()
		case <-presence:
			writePresence()
			flusher.Flush()
		case snapshot := <-progress:
			fmt.Fprintf(w, "event: user-state\ndata: %s\n\n", snapshot)
			flusher.Flush()
		case key := <-apps:
			fmt.Fprintf(w, "event: app-state\ndata: %s\n\n", key)
			flusher.Flush()
		case room := <-boards:
			fmt.Fprintf(w, "event: whiteboards\ndata: %s\n\n", asJSON(map[string]string{"conversation_id": room}))
			flusher.Flush()
		case room := <-reactions:
			fmt.Fprintf(w, "event: reactions\ndata: %s\n\n", asJSON(map[string]string{"conversation_id": room}))
			flusher.Flush()
		case <-heartbeat.C:
			io.WriteString(w, ": connected\n\n")
			flusher.Flush()
		}
	}
}

// resumeWork 恢复原任务与已有行动现场，不用伪造一条用户聊天来“再催一次”。
// 只能恢复真实失败/暂停的工作；已完成、已取消或已被新消息替代的不重放。
func (a *API) resumeWork(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var room, status, kind string
	if err := a.engine.Store.db.QueryRow("SELECT coalesce(conversation_id,''),status,kind FROM work WHERE id=?", id).Scan(&room, &status, &kind); err != nil {
		respond(w, 404, map[string]string{"error": "找不到这项工作"})
		return
	}
	if status != "failed" && status != "paused" {
		respond(w, 409, map[string]string{"error": "这项工作当前不需要恢复"})
		return
	}
	var c Conversation
	var err error
	if room != "" {
		c, err = a.engine.Store.Conversation(room)
	}
	if err != nil {
		a.fail(w, err)
		return
	}
	if c.Archived() {
		respond(w, 409, map[string]string{"error": "此群聊已归档，请先取消归档后再恢复"})
		return
	}
	if ((kind == "research" || kind == "revisit") && c.ResearchPaused) || (kind != "research" && c.DiscussionPaused) {
		respond(w, 409, map[string]string{"error": "请先恢复这个聊天中的相关活动"})
		return
	}
	result, err := a.engine.Store.db.Exec("UPDATE work SET status='pending',kind=CASE WHEN kind='chat' THEN 'followup' ELSE kind END,due_at=? WHERE id=? AND status IN ('failed','paused')", time.Now().UnixMilli(), id)
	if err != nil {
		a.fail(w, err)
		return
	}
	n, err := result.RowsAffected()
	if err != nil {
		a.fail(w, err)
		return
	}
	if n != 1 {
		respond(w, 409, map[string]string{"error": "工作状态已经改变"})
		return
	}
	a.engine.Hub.Publish(room)
	respond(w, 200, map[string]string{"status": "pending"})
}
