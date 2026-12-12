package dropby

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

	"drop_by/internal/dropby/model/gemini"
	"drop_by/internal/dropby/model/openai"
	"drop_by/internal/dropby/tools/artifact"
)

// 同一聊天里，真人和两个成员依次修改同一篇，故意让迟到的请求使用旧版本。
func TestArtifactCollaborativeEdits(t *testing.T) {
	s, c, people := groupWithMembers(t, 2)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	b := Toolbox{Store: s, Hub: NewHub(), Config: testConfig()}
	w := addWork(t, s, c, people[0], "research")
	out, err := b.saveArtifact(context.Background(), c, people[0], w, Artifact{Title: "手稿", Content: "重复，重复。"})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(map[string]any)["artifact_id"].(string)
	path := "/api/conversations/" + c.ID + "/artifacts/" + id
	save := func(body string) Artifact {
		t.Helper()
		var got Artifact
		if err := json.Unmarshal(requestChat(t, h, "POST", path, body, 200).Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := save(`{"base_version":1,"content":"重复，重复。尾声"}`)
	if got.Version != 2 || got.MemberID != "user" || got.Format != "markdown" {
		t.Fatalf("真人保存 %+v", got)
	}
	requestChat(t, h, "POST", path, `{"base_version":1,"content":"迟到"}`, 409)
	requestChat(t, h, "GET", "/api/artifacts/"+id+"?room=elsewhere", "", 404)
	// 不完整的组合修改、重复而未指定位置的原文、以及过期工具调用都不能产生版本。
	w2 := addWork(t, s, c, people[1], "research")
	edit := func(base int, edits []artifact.Edit, success bool) {
		t.Helper()
		result, err := b.Execute(context.Background(), c, people[1], w2, toolCall("save_artifact", map[string]any{"id": id, "base_version": base, "edits": edits}))
		if err != nil || strings.Contains(result, "succeeded") != success {
			t.Fatalf("%s %v", result, err)
		}
	}
	word, empty := "落日", ""
	edit(1, []artifact.Edit{{Old: "尾声", New: &word}}, false)
	edit(2, []artifact.Edit{{Old: "重复", New: &word}}, false)
	edit(2, []artifact.Edit{{Old: "尾声", New: &word}, {Old: "没有", New: &word}}, false)
	edit(2, []artifact.Edit{{Old: "重复", New: &word, Occurrence: 2}, {Old: "尾声", New: &empty}}, true)
	history, err := s.ArtifactVersions(id)
	if err != nil || len(history) != 3 || history[0].Content != "重复，落日。" || history[0].MemberID != people[1].ID || history[0].Title != "手稿" {
		t.Fatalf("工具保存 %+v %v", history, err)
	}
	// 恢复追加记录，并且不通过聊天发送，也不覆盖历史下载。
	got = save(`{"base_version":3,"restore_version":1}`)
	if got.Version != 4 || got.Content != history[2].Content {
		t.Fatalf("恢复失败 %+v", got)
	}
	if text := requestChat(t, h, "GET", "/api/artifacts/"+id+"/download?version=3", "", 200).Body.String(); text != history[0].Content {
		t.Fatal(text)
	}
	if list, err := s.Messages(c.ID, 0, 10); err != nil || len(list) != 0 {
		t.Fatalf("意外的消息 %+v %v", list, err)
	}
}

// 按正式网页使用的 multipart 协议发送截图。检查回读、原消息与显式回复的两种提供方请求。
func TestArtifactAnnotationVision(t *testing.T) {
	s, c, m := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	b := Toolbox{Store: s, Hub: NewHub()}
	out, err := b.saveArtifact(context.Background(), c, m, Work{}, Artifact{Title: "网页", Format: "html", Content: "<h1>海岸</h1>"})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(map[string]any)["artifact_id"].(string)
	q := ArtifactQuote{ArtifactID: id, Version: 1, Annotation: &ArtifactAnnotation{Width: 820, Height: 900, Marks: []ArtifactMark{{Number: 1, Selector: "#hero", Label: "海岸", Rect: [4]float64{12, 15, 200, 30}, Freehand: true}}}}
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	if err = form.WriteField("message", asJSON(map[string]any{"artifact_quote": q, "body": "这部分怎么样？"})); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("attachments", "网页标注.png")
	if err != nil {
		t.Fatal(err)
	}
	if err = png.Encode(part, image.NewRGBA(image.Rect(0, 0, 40, 50))); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://localhost/api/conversations/"+c.ID+"/messages", &buf)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatal(rec.Body)
	}
	msgs, err := s.Messages(c.ID, 0, 10)
	q.Title = "网页"
	if err != nil || len(msgs) != 1 || asJSON(msgs[0].ArtifactQuote) != asJSON(q) {
		t.Fatalf("%+v %v", msgs, err)
	}
	reply := userMessage(c, "请改一下")
	reply.ReplyTo = msgs[0].ID
	for _, batch := range [][]Message{msgs, {reply}} {
		input, err := s.attachVision(appendDeliveredMessages(nil, batch))
		if err != nil {
			t.Fatal(err)
		}
		open, err := (&openai.Client{}).Build(input, 0, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		gem, err := (&gemini.Client{}).Build(input, -1, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range [][]byte{open, gem} {
			if visionInputCount(raw) != 1 || !bytes.Contains(raw, []byte("#hero")) || !bytes.Contains(raw, []byte(id)) || !bytes.Contains(raw, []byte("rect_xywh")) {
				t.Fatalf("没有交付标注 %s", raw)
			}
		}
	}
}

// 成员可以根据标注只改一个元素。恢复旧网页时保留所有脚本、格式和历史预览。
func TestHTMLArtifactEditAndRestore(t *testing.T) {
	s, c, m := fixture(t)
	b := Toolbox{Store: s, Hub: NewHub()}
	h := NewHandler(NewEngine(s, nil, testConfig()))
	original := `<h1>标题</h1><button onclick="this.hidden=true">关闭</button>`
	out, err := b.saveArtifact(context.Background(), c, m, Work{}, Artifact{Title: "交互网页", Format: "html", Content: original})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(map[string]any)["artifact_id"].(string)
	next := "收起"
	if _, err = b.saveArtifact(context.Background(), c, m, Work{}, Artifact{ID: id, Version: 1}, artifact.Edit{Old: "关闭", New: &next}); err != nil {
		t.Fatal(err)
	}
	path := "/api/conversations/" + c.ID + "/artifacts/" + id
	requestChat(t, h, "POST", path, `{"base_version":2,"restore_version":1}`, 200)
	for version, want := range map[string]string{"1": original, "2": strings.Replace(original, "关闭", "收起", 1), "3": original} {
		got := requestChat(t, h, "GET", "/api/artifacts/"+id+"/preview?version="+version, "", 200).Body.String()
		if got != want {
			t.Fatalf("版本 %s 预览不一致 %s", version, got)
		}
	}
}
