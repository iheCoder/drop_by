package dropby

import (
	"encoding/json"
	"strings"
	"testing"
)

// 从真实失败保存回执出发。全文跨越默认页长，包含汉字、换行、引号和
// 需要转义的 JSON 键；整理工具既能保留整个失败调用，也能只保留读到的一页。
func TestArgumentPagesSurviveFailedSaveAndOrganization(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := NewEngine(s, nil, testConfig()).Tools
	type receipt struct {
		ID     string `json:"tool_run_id"`
		Status string
		Result json.RawMessage
	}
	call := func(tool string, args any, expected string) receipt {
		t.Helper()
		raw, err := box.Execute(t.Context(), c, m, w, toolCall(tool, args))
		var reply receipt
		if err != nil || json.Unmarshal([]byte(raw), &reply) != nil || reply.Status != expected || reply.ID == "" {
			t.Fatalf("%s %s %v", tool, reply.Status, err)
		}
		return reply
	}
	prefix := strings.Repeat("稿", 30000)
	tail := "末段\n“尾声”🙂"
	draft := prefix + tail
	original := call("save_artifact", map[string]any{"title": "草稿", "format": "invalid", "content": draft, "a/b~c": []any{map[string]string{"text": tail}}}, "failed")
	read := func(path string, offset, length int, query string) receipt {
		return call("external_recall", map[string]any{"id": original.ID, "path": "/arguments" + path, "offset": offset, "length": length, "keyword": query}, "succeeded")
	}
	page := read("/content", 30000, 3, "")
	var part struct {
		Content string
		Path    string `json:"path"`
		Next    int    `json:"next_offset"`
		Total   int    `json:"total_chars"`
		More    bool   `json:"has_more"`
	}
	if json.Unmarshal(page.Result, &part) != nil || part.Content != "末段\n" || part.Next != 30003 || part.Total != 30000+len([]rune(tail)) || part.Path != "/arguments/content" || !part.More || strings.Contains(string(page.Result), strings.Repeat("稿", 10)) {
		t.Fatalf("入参页错误 %s", page.Result)
	}
	last := read("/content", part.Next, 500, "")
	if !strings.Contains(string(last.Result), "“尾声”🙂") || !strings.Contains(string(last.Result), `"has_more":false`) {
		t.Fatal("跨页结尾丢失")
	}
	found := read("/a~1b~0c/0/text", 0, 4, "尾声")
	if !strings.Contains(string(found.Result), "尾声”🙂") {
		t.Fatal(string(found.Result))
	}
	miss := read("/content", 0, 1, "不存在的句子")
	if !strings.Contains(string(miss.Result), `"found":false`) || strings.Contains(string(miss.Result), prefix) {
		t.Fatal("搜索未命中却回显全文")
	}
	call("external_recall", map[string]any{"id": original.ID, "path": "/arguments/不存在"}, "failed")
	// 仅取一个字符时不得额外带回整份草稿。
	short := call("external_recall", map[string]any{"id": original.ID, "length": 1}, "succeeded")
	if strings.Contains(string(short.Result), prefix) || !strings.Contains(string(short.Result), `"next_offset":1`) {
		t.Fatal("单条读取越过指定长度")
	}
	selected, err := s.organizeContext(c, m, asJSON(map[string]any{"note": "", "keep_tool_run_ids": []string{original.ID, page.ID}}))
	if err != nil || len(selected.ToolRuns) != 2 || selected.ToolRuns[0].Status != "failed" || !strings.Contains(string(selected.ToolRuns[0].Arguments), prefix) {
		t.Fatal("未保留失败保存的入参", err)
	}
	// 真的超限时先换出整篇，正在用的页仍在。凭入口读取末尾验证原件完好。
	window := []ChatMessage{{Role: "user", Content: organizedContextPrefix + asJSON(selected)}}
	if !deferLargestSource(window, true, true, false) || strings.Contains(window[0].Content, prefix) || !strings.Contains(window[0].Content, page.ID) || !strings.Contains(window[0].Content, original.ID) || !strings.Contains(window[0].Content, "末段") {
		t.Fatal("分段与原文来源未同时保留")
	}
	if !strings.Contains(string(read("/content", 30000, 100, "").Result), "“尾声”🙂") {
		t.Fatal("换出窗口后无法找回原句")
	}
}

// 公告和已保存作品可以只留下有含义的便笺和来源。再次打开时核对实际
// 中文段落，防止仅保存了一个看似可用的 ID。
func TestOrganizedSourcesReopenAnnouncementAndSavedDraft(t *testing.T) {
	s, c, m := fixture(t)
	w := addWork(t, s, c, m, "chat")
	box := NewEngine(s, nil, testConfig()).Tools
	msg := userMessage(c, strings.Repeat("背景。", 3000)+"董事确认辞职。")
	if err := s.Publish(msg, c.Revision); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args any) json.RawMessage {
		t.Helper()
		raw, err := box.Execute(t.Context(), c, m, w, toolCall(name, args))
		var r struct {
			Status string
			Result json.RawMessage
		}
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.Status != "succeeded" {
			t.Fatalf("%s %v %s", name, err, r.Result)
		}
		return r.Result
	}
	saved := run("save_artifact", map[string]string{"title": "长文", "content": strings.Repeat("稿", 7000) + "仍能读到的结尾"})
	var artifact struct {
		ID      string `json:"artifact_id"`
		Version int
	}
	if err := json.Unmarshal(saved, &artifact); err != nil || artifact.ID == "" {
		t.Fatal("保存失败", err)
	}
	note := "公告确认辞职，没写原因 " + msg.ID + "；文章已保存 " + artifact.ID
	organized := run("organize_context", map[string]any{"note": note})
	if !strings.Contains(string(organized), note) || strings.Contains(string(organized), "背景。") || strings.Contains(string(organized), strings.Repeat("稿", 20)) {
		t.Fatal("便笺重复带回全文")
	}
	if raw := run("recall", map[string]any{"id": msg.ID, "offset": 9000, "length": 7}); !strings.Contains(string(raw), "董事确认辞职。") {
		t.Fatal("公告原句回读失败", string(raw))
	}
	if raw := run("recall", map[string]any{"id": artifact.ID, "version": artifact.Version, "offset": 7000, "length": 10}); !strings.Contains(string(raw), "仍能读到的结尾") {
		t.Fatal("作品结尾回读失败", string(raw))
	}
}
