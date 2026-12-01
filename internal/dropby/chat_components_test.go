package dropby

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"drop_by/internal/dropby/model/gemini"
	"drop_by/internal/dropby/model/openai"
)

func requestChat(t *testing.T, h http.Handler, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://localhost"+path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: %d, %s", method, path, rec.Code, rec.Body)
	}
	return rec
}

func TestChatImageUploadAndProviderInputs(t *testing.T) {
	s, c, m := fixture(t)
	h := NewHandler(NewEngine(s, nil, testConfig()))
	var pixels, payload bytes.Buffer
	if err := png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 21, 15))); err != nil {
		t.Fatal(err)
	}
	form := multipart.NewWriter(&payload)
	if err := form.WriteField("message", asJSON(map[string]any{"mentions": []string{m.ID}})); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("images", "screenshot.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(pixels.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	path := "/api/conversations/" + c.ID
	req := httptest.NewRequest("POST", "http://localhost"+path+"/messages", &payload)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var saved Message
	if err = json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	list, err := s.Messages(c.ID, 0, 10)
	if err != nil || len(list) != 1 || len(list[0].Images) != 1 || list[0].Images[0].Width != 21 || list[0].Body != "" {
		t.Fatalf("saved: %+v, %v", list, err)
	}
	file := requestChat(t, h, "GET", path+"/messages/"+saved.ID+"/images/0", "", 200)
	if !bytes.Equal(file.Body.Bytes(), pixels.Bytes()) || file.Header().Get("Content-Type") != "image/png" {
		t.Fatal("stored image changed")
	}
	requestChat(t, h, "GET", "/api/conversations/another/messages/"+saved.ID+"/images/0", "", 404)
	png64 := base64.StdEncoding.EncodeToString(pixels.Bytes())
	reply := userMessage(c, "这张图怎么样？")
	reply.ReplyTo = saved.ID
	if err = s.AddUserMessage(reply, testConfig().ExploreInterval); err != nil {
		t.Fatal(err)
	}
	list, err = s.Messages(c.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, history := range [][]ChatMessage{
		appendDeliveredMessages(nil, list[:1]),
		appendDeliveredMessages(nil, list[1:]),
		{{Role: "user", Content: asJSON(map[string]any{"new_messages": list[:1]}), PendingDelivery: true}},
	} {
		input, err := s.attachVision(history)
		if err != nil {
			t.Fatal(err)
		}
		ai := &openai.Client{CacheBreakpoints: true}
		open, err := ai.Build(input, 0, nil, false, nil)
		if err != nil || !bytes.Contains(open, []byte(`"type":"input_image"`)) || !bytes.Contains(open, []byte(png64)) || !bytes.Contains(open, []byte("prompt_cache_breakpoint")) {
			t.Fatalf("openai req does not carry image through cache path: %s, %v", open, err)
		}
		g, err := (&gemini.Client{}).Build(input, -1, nil, false, nil)
		if err != nil || !bytes.Contains(g, []byte(`"inlineData"`)) || !bytes.Contains(g, []byte(png64)) {
			t.Fatalf("gemini req=%s, %v", g, err)
		}
		for _, raw := range [][]byte{open, g} {
			if visionInputCount(raw) != 1 || bytes.Contains([]byte(modelTraceInput(raw)), []byte(png64)) {
				t.Fatalf("trace redaction failed: %s", raw)
			}
		}
		if bytes.Contains([]byte(asJSON(input)), []byte(png64)) {
			t.Fatal("image copied into saved working context")
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if !bytes.Contains(body["input"], []byte(png64)) || !bytes.Contains(body["input"], []byte("input_image")) {
			t.Errorf("上游没有收到真实的图片输入：%s %s", r.URL.Path, body["input"])
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/responses/input_tokens" {
			_, _ = w.Write([]byte(`{"input_tokens":120}`))
			return
		}
		if r.URL.Path != "/responses" {
			t.Errorf("请求走错接口 %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"看到图片了"}]}],"usage":{"input_tokens":120,"output_tokens":6}}`))
	}))
	defer upstream.Close()
	cfg := testConfig()
	cfg.setModelEndpoint(upstream.URL)
	model := &HTTPModel{Config: cfg, Store: s, Client: upstream.Client()}
	output, err := model.Complete(t.Context(), appendDeliveredMessages(nil, list), nil, false)
	if err != nil || output.Content != "看到图片了" {
		t.Fatalf("实际传输失败：%+v %v", output, err)
	}

}
