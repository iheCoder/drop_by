package dropby

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 本地测试的真值独立于成员看到的浏览器回执。
type browserFixture struct {
	URL, Answer string
	Cards       []struct{ Name, Number, Shape, Color string }
}

// 只在显式启动的实验中注入。一个进程对应这一次工作，按成员发出的调用顺序交换 JSON。
// 使用流式解码，长网页不会被按行读取器的默认大小截断。
func experimentalBrowser(t *testing.T, mode string, box *Toolbox) browserFixture {
	t.Helper()
	args := []string{"../../experiments/browser/worker.mjs"}
	if mode == "daily" {
		args = append(args, "--profile")
	} else if mode == "visual" {
		args = append(args, "--visual")
	} else if mode == "local" {
		args = append(args, "--fixture")
	}
	cmd := exec.Command("node", args...)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	enc, dec := json.NewEncoder(in), json.NewDecoder(out)
	var fixture browserFixture
	if mode == "local" || mode == "visual" {
		if err := dec.Decode(&fixture); err != nil {
			t.Fatal(err)
		}
	}
	box.browser = func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t.Logf("browser %s", args)
		if err := enc.Encode(args); err != nil {
			return nil, err
		}
		var result struct {
			Result json.RawMessage
			Error  string
			Tabs   json.RawMessage
		}
		if err := dec.Decode(&result); err != nil {
			return nil, err
		}
		if result.Error != "" {
			return result.Result, fmt.Errorf("%s (tabs=%s)", result.Error, result.Tabs)
		}
		return result.Result, ctx.Err()
	}
	return fixture
}

// 从只读连接取指定成员的名字和人物说明。正式库不参与实验工作的写入、历史组装和费用统计。
func TestLiveBrowserMember(t *testing.T) {
	dir := os.Getenv("DROPBY_BROWSER_TRIAL_DIR")
	if dir == "" {
		t.Skip("显式指定独立实验目录后才会调用收费模型")
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	src, err := sql.Open("sqlite", "file:"+os.Getenv("DROPBY_BROWSER_SOURCE")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	var m Member
	err = src.QueryRow("SELECT json_extract(data,'$.name'),json_extract(data,'$.profile') FROM members WHERE id=?", os.Getenv("DROPBY_BROWSER_MEMBER")).Scan(&m.Name, &m.Profile)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = dir
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mode := os.Getenv("DROPBY_BROWSER_MODE")
	task := os.Getenv("DROPBY_BROWSER_TASK")
	if mode == "" {
		mode = "local"
		if task != "" {
			mode = "public"
		}
	}
	m.ID, m.CreatedAt, m.Tools = "trial", now(), []string{"browser"}
	if mode == "choice" || mode == "daily" {
		if cfg.SearchKey == "" {
			t.Fatal("三工具实验缺少搜索配置")
		}
		m.Tools = []string{"search", "read_page", "browser"}
	}
	if err = s.AddMember(m); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation("浏览器实验", "direct", []string{m.ID}, cfg.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: &http.Client{Timeout: cfg.ModelRequestTimeout}}, cfg)
	fixture := experimentalBrowser(t, mode, e.Tools)
	url, answer := fixture.URL, fixture.Answer
	if mode == "visual" {
		task = "请去 " + url + " 看一下画廊。把甲乙两张卡分别在独立标签页里打开，保留两页，对照看看各是什么颜色、什么形状、画的编号是什么？告诉我两张卡的区别。"
	} else if mode == "local" {
		task = "用浏览器去 " + url + " 查一下「海风」的讨论。有人在评论的回复里留了一个回信编号，帮我把完整编号找回来。"
	}
	if task == "" {
		t.Fatal("未指定实验任务")
	}
	msg := userMessage(c, task)
	if err = s.Publish(msg, c.Revision); err != nil {
		t.Fatal(err)
	}
	w := Work{ID: newID("work"), ConversationID: c.ID, MemberID: m.ID, Kind: "chat", SourceID: msg.ID, Status: "running", CreatedAt: now()}
	if err = s.Guard(c.ID, c.Revision, func(tx *sql.Tx) error { return insertWork(tx, w) }); err != nil {
		t.Fatal(err)
	}

	// 直接进入真实成员行动循环，工具调用和发送均由模型决定。报告从数据库取全部调用，不使用 UI 的最近记录页。
	_, actionErr := e.memberAction(t.Context(), c, m, w)
	var report struct {
		Member, Task, Expected, Failure string
		Fixture                         browserFixture
		Enabled                         []string
		Messages                        []Message
		Tools, Usage                    json.RawMessage
	}
	report.Member, report.Task, report.Expected = m.Name, task, answer
	report.Fixture = fixture
	for _, def := range e.Tools.Definitions(m, c, w) {
		report.Enabled = append(report.Enabled, def.Function.Name)
	}
	if actionErr != nil {
		report.Failure = actionErr.Error()
	}
	report.Messages, err = s.Messages(c.ID, 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	var tools, usage string
	if err = s.db.QueryRow(`SELECT json_group_array(json_object('id',id,'name',name,'arguments',json(arguments),'status',status,'result',CASE WHEN json_valid(result) THEN json(json_remove(result,'$.screenshot.data','$.browser.screenshot.data')) ELSE result END)) FROM (SELECT * FROM tool_runs ORDER BY rowid)`).Scan(&tools); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT json_group_array(json_object('id',id,'purpose',purpose,'provider',provider,'model',model,'status',status,'outcome',outcome,'input',input_tokens,'cached',cached_tokens,'output',output_tokens,'cost_micros',cost_micros,'reserved_micros',reserved_micros)) FROM (SELECT * FROM usage_calls ORDER BY id)`).Scan(&usage); err != nil {
		t.Fatal(err)
	}
	// 方便人工核验。报告只放索引与元信息，原始字节仍完整保存在本轮库中。
	rows, err := s.db.Query("SELECT id,json_extract(result,'$.screenshot.data'),json_extract(result,'$.screenshot.mime') FROM tool_runs WHERE name='browser' AND status='succeeded' AND json_extract(result,'$.screenshot.data') IS NOT NULL")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, b64, mime string
		if err = rows.Scan(&id, &b64, &mime); err != nil {
			t.Fatal(err)
		}
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || http.DetectContentType(data) != mime {
			t.Fatal("图片数据异常", err)
		}
		if err = os.WriteFile(filepath.Join(dir, id+"."+strings.TrimPrefix(mime, "image/")), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	report.Tools, report.Usage = json.RawMessage(tools), json.RawMessage(usage)
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "report.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if actionErr != nil {
		t.Fatal(actionErr)
	}
	var delivered strings.Builder
	for _, message := range report.Messages {
		if message.AuthorID == m.ID {
			delivered.WriteString(message.Body)
		}
	}
	t.Logf("%s: %s", m.Name, delivered.String())
	var calls int
	if err = s.db.QueryRow("SELECT count(*) FROM tool_runs WHERE name='browser' AND status='succeeded'").Scan(&calls); err != nil {
		t.Fatal(err)
	}
	if (calls == 0 && mode != "choice" && mode != "daily") || delivered.Len() == 0 {
		t.Error("没有成功的浏览器操作或没有实际回复")
	}
	if answer != "" && (!strings.Contains(tools, answer) || !strings.Contains(delivered.String(), strings.TrimPrefix(answer, "回信编号 "))) {
		t.Error("工具回执或成员回复中缺少本次随机编号")
	}
	for _, card := range fixture.Cards {
		// 不能把 send_message 自己回显的答案算进网页文字。只有浏览器的结构和元信息参与泄漏检查。
		var leaked, shots int
		if err = s.db.QueryRow(`SELECT count(*) FILTER(WHERE instr(json_remove(result,'$.screenshot.data'),?)>0),
		  count(*) FILTER(WHERE json_extract(result,'$.screenshot.data') IS NOT NULL)
		  FROM tool_runs WHERE name='browser'`, card.Number).Scan(&leaked, &shots); err != nil {
			t.Fatal(err)
		}
		if leaked != 0 || shots == 0 {
			t.Errorf("无法独立核对视觉输入，文字命中 %d、截图 %d", leaked, shots)
		}
		if !strings.Contains(delivered.String(), card.Number) {
			t.Errorf("%s卡编号不匹配", card.Name)
		}
	}
	after, err := s.Member(m.ID)
	if err != nil || after.Profile != m.Profile {
		t.Fatal("未能核对原始人格", err)
	}
}
