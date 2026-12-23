package dropby

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	stdimage "image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"drop_by/internal/dropby/tools/workspace"
)

func testPNGBytes(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	img.Set(0, 0, c)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, G: 80, B: 40, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestImageConfigValidationAndCatalog(t *testing.T) {
	// 1. 省略 image 段时，工具不可用且老配置零侵入。
	cfg, err := decodeConfig(strings.NewReader(`
models:
  providers:
    OpenAI:
      protocol: openai_responses
      base_url: https://api.openai.com/v1
      api_key: test-key
`), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ImageReady() {
		t.Fatal("未配置 image 段时不应就绪")
	}

	// 2. 多个模型缺 default、未登记费率、或 transparent+jpeg 均在启动阶段拦截。
	for name, body := range map[string]string{
		"missing_default": `
image:
  models:
    flare: {provider: OpenAI, model: gpt-image-2.6-flare}
    sunburst: {provider: OpenAI, model: gpt-image-2.6-sunburst}
`,
		"unknown_price": `
image:
  models:
    bad: {provider: OpenAI, model: gpt-image-unknown}
`,
		"transparent_jpeg": `
image:
  models:
    bad:
      provider: OpenAI
      model: gpt-image-2.6-flare
      options: {background: transparent, output_format: jpeg}
`,
	} {
		if _, err := decodeConfig(strings.NewReader(body), func(k string) string {
			if k == "OPENAI_API_KEY" {
				return "k"
			}
			return ""
		}); err == nil {
			t.Fatalf("%s 预期配置报错，却通过了", name)
		}
	}

	// 3. 即使全部对话场景走 Gemini，只要 image.models 引用 OpenAI 且有密钥，生图自动就绪并向默认成员开放。
	multiCfg, err := decodeConfig(strings.NewReader(`
models:
  providers:
    Gemini:
      protocol: gemini_generate_content
      base_url: https://generativelanguage.googleapis.com
      api_key: gem-key
    OpenAI:
      protocol: openai_responses
      base_url: http://127.0.0.1:9999/v1
      api_key: oai-key
  scenes:
    chat: {provider: Gemini, model: gemini-4-hydrogen}
    quick_decision: {provider: Gemini, model: gemini-3.5-flash-lite}
    research: {provider: Gemini, model: gemini-4-hydrogen}
    personal_exploration: {provider: Gemini, model: gemini-4-hydrogen}
    member_settings: {provider: Gemini, model: gemini-4-hydrogen}
image:
  default: flare
  timeout: 2m
  models:
    flare:
      description: 快速草图
      api: openai_images
      provider: OpenAI
      model: gpt-image-2.6-flare
      options: {output_format: png, quality: medium}
    sunburst:
      description: 精细改图
      api: openai_images
      provider: OpenAI
      model: gpt-image-2.6-sunburst
      options: {output_format: png, quality: high}
`), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if !multiCfg.ImageReady() {
		t.Fatal("多模型生图配置应就绪")
	}
	if multiCfg.ImageTimeout().String() != "2m0s" {
		t.Fatalf("ImageTimeout = %v, want 2m", multiCfg.ImageTimeout())
	}

	s, c, m := fixture(t)
	box := NewEngine(s, nil, multiCfg).Tools
	defs := box.Definitions(m, c, Work{Kind: "chat", ConversationID: c.ID, MemberID: m.ID})
	found := false
	for _, d := range defs {
		if d.Function.Name == "generate_image" {
			found = true
			if d.Discovery == nil || d.Discovery.Name != "creative_media" {
				t.Fatalf("generate_image 应按需发现：%#v", d.Discovery)
			}
			params := d.Function.Parameters.(map[string]any)["properties"].(map[string]any)
			modelParam := params["model"].(map[string]any)
			enum := modelParam["enum"].([]string)
			if strings.Join(enum, ",") != "flare,sunburst" {
				t.Fatalf("模型枚举 = %v", enum)
			}
		}
	}
	if !found {
		t.Fatal("默认工具清单成员应自动获得 generate_image")
	}

	// 暂停研究时收起；自定义工具清单未含 generate_image 时不自动注入。
	paused := c
	paused.ResearchPaused = true
	for _, d := range box.Definitions(m, paused, Work{Kind: "chat", ConversationID: c.ID, MemberID: m.ID}) {
		if d.Function.Name == "generate_image" {
			t.Fatal("暂停研究时不应提供 generate_image")
		}
	}
	custom := m
	custom.Tools = []string{"save_artifact"}
	for _, d := range box.Definitions(custom, c, Work{Kind: "chat", ConversationID: c.ID, MemberID: m.ID}) {
		if d.Function.Name == "generate_image" {
			t.Fatal("自定义工具清单不应被强制加入 generate_image")
		}
	}
}

func TestImageGenerationEndToEndVisionEditWorkspaceAndPermissions(t *testing.T) {
	pngA1 := testPNGBytes(t, 48, 32, color.RGBA{R: 10, G: 100, B: 90, A: 255})
	pngA2 := testPNGBytes(t, 48, 32, color.RGBA{R: 20, G: 120, B: 110, A: 255})
	pngEdit := testPNGBytes(t, 64, 48, color.RGBA{R: 80, G: 40, B: 160, A: 255})
	userJPG := testJPEGBytes(t, 32, 32)

	type capturedReq struct {
		path      string
		ct        string
		jsonBody  map[string]any
		fields    map[string]string
		fileField []string
		fileMIME  []string
		fileBytes [][]byte
	}
	var reqs []capturedReq

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap := capturedReq{path: r.URL.Path, ct: r.Header.Get("Content-Type")}
		if strings.HasPrefix(cap.ct, "application/json") {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &cap.jsonBody)
		} else {
			if err := r.ParseMultipartForm(16 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			cap.fields = map[string]string{}
			for k, vs := range r.MultipartForm.Value {
				if len(vs) > 0 {
					cap.fields[k] = vs[0]
				}
			}
			for _, key := range []string{"image", "image[]", "mask"} {
				for _, h := range r.MultipartForm.File[key] {
					f, _ := h.Open()
					data, _ := io.ReadAll(f)
					f.Close()
					cap.fileField = append(cap.fileField, key)
					cap.fileMIME = append(cap.fileMIME, h.Header.Get("Content-Type"))
					cap.fileBytes = append(cap.fileBytes, data)
				}
			}
		}
		reqs = append(reqs, cap)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/images/generations" {
			n := 1
			if rawN, ok := cap.jsonBody["n"].(float64); ok && int(rawN) > 0 {
				n = int(rawN)
			}
			// 贴合 OpenAI 官方契约：仅 n=1 时返回 encrypted_edit_state；多图生成不返回编辑状态。
			items := []map[string]any{{
				"b64_json":       base64.StdEncoding.EncodeToString(pngA1),
				"revised_prompt": "雨夜旧书店复古票根 v1",
			}}
			if n == 1 {
				items[0]["encrypted_edit_state"] = "enc-state-001"
			} else {
				items = append(items, map[string]any{
					"b64_json": base64.StdEncoding.EncodeToString(pngA2),
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created":    1797872400,
				"background": "transparent",
				"vendor_tag": "gen-v1",
				"data":       items,
				"usage": map[string]any{
					"input_tokens":  50,
					"output_tokens": 4000,
					"total_tokens":  4050,
					"input_tokens_details": map[string]any{
						"text_tokens":  50,
						"image_tokens": 0,
					},
				},
			})
			return
		}
		// 模拟 OpenAI /v1/images/edits 严格校验：携带 encrypted_edit_state 时拒绝 n!=1、mask 或 >2 张图。
		if cap.fields["encrypted_edit_state"] != "" {
			if (cap.fields["n"] != "" && cap.fields["n"] != "1") || len(cap.fileBytes) > 2 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"encrypted_edit_state rejected for incompatible parameters","type":"invalid_request_error"}}`))
				return
			}
			for _, f := range cap.fileField {
				if f == "mask" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"encrypted_edit_state cannot be used with mask","type":"invalid_request_error"}}`))
					return
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"created": 1797872500,
			"data": []map[string]any{{
				"b64_json":             base64.StdEncoding.EncodeToString(pngEdit),
				"encrypted_edit_state": "enc-state-edit-002",
			}},
			"usage": map[string]any{
				"input_tokens":  1100,
				"output_tokens": 3000,
				"total_tokens":  4100,
				"input_tokens_details": map[string]any{
					"text_tokens":  76,
					"image_tokens": 1024,
				},
			},
		})
	}))
	defer srv.Close()

	cfg, err := decodeConfig(strings.NewReader(`
server:
  data_dir: `+t.TempDir()+`
capabilities:
  workspace:
    enabled: true
models:
  providers:
    OpenAI:
      protocol: openai_responses
      base_url: `+srv.URL+`/v1
      api_key: test-secret-key
image:
  default: flare
  models:
    flare:
      description: 快图
      api: openai_images
      provider: OpenAI
      model: gpt-image-2.6-flare
      options: {output_format: png, quality: medium}
    sunburst:
      description: 精修
      api: openai_images
      provider: OpenAI
      model: gpt-image-2.6-sunburst
      options: {output_format: png, quality: high}
`), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.Capabilities.Workspace = workspace.Config{Enabled: true}

	s, err := OpenStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	memberA := Member{ID: "mem_a", Name: "阿岚", Direction: "画师", Profile: "画师", Tools: defaultMemberTools(), CreatedAt: now()}
	memberB := Member{ID: "mem_b", Name: "小禾", Direction: "策展", Profile: "策展", Tools: defaultMemberTools(), CreatedAt: now()}
	memberC := Member{ID: "mem_c", Name: "路人", Direction: "旁观", Profile: "旁观", Tools: defaultMemberTools(), CreatedAt: now()}
	for _, mem := range []Member{memberA, memberB, memberC} {
		if err := s.AddMember(mem); err != nil {
			t.Fatal(err)
		}
	}
	room, err := s.CreateConversation("设计群", "group", []string{memberA.ID, memberB.ID}, cfg.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}

	// 先由真人上传一张参考 JPEG，方便后续测试多图改图。
	userMsg := Message{
		ID:             "m_user_photo",
		ConversationID: room.ID,
		AuthorID:       "user",
		Body:           "参考一下这个色调",
		Images:         []ChatImage{{Name: "ref.jpg", MIME: "image/jpeg", Width: 32, Height: 32}},
		imageData:      [][]byte{userJPG},
		CreatedAt:      now(),
	}
	if err := s.AddUserMessage(userMsg, cfg.ExploreInterval); err != nil {
		t.Fatal(err)
	}
	room, err = s.Conversation(room.ID)
	if err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(s, nil, cfg)
	box := eng.Tools
	handler := NewHandler(eng)
	workA := addWork(t, s, room, memberA, "chat")
	workB := addWork(t, s, room, memberB, "chat")
	workC := addWork(t, s, Conversation{}, memberC, "explore")

	// 1. 成员 A 文生图（n=1 获得连续改图状态；显式参数 + 自定义尺寸 + 未知原生字段透传）。
	genCall := toolCall("generate_image", map[string]any{
		"prompt":        "雨夜旧书店复古票根",
		"model":         "sunburst",
		"size":          "1920x1088",
		"quality":       "high",
		"background":    "transparent",
		"output_format": "png",
		"n":             1,
		"custom_native": "keep-me",
	})
	rawReceipt, err := box.Execute(t.Context(), room, memberA, workA, genCall)
	if err != nil {
		t.Fatalf("generate_image failed: %v", err)
	}
	if len(reqs) != 1 || reqs[0].path != "/v1/images/generations" {
		t.Fatalf("unexpected request: %+v", reqs)
	}
	if reqs[0].jsonBody["model"] != "gpt-image-2.6-sunburst" || reqs[0].jsonBody["size"] != "1920x1088" || reqs[0].jsonBody["custom_native"] != "keep-me" {
		t.Fatalf("native params not preserved: %+v", reqs[0].jsonBody)
	}
	if strings.Contains(rawReceipt, base64.StdEncoding.EncodeToString(pngA1)) || strings.Contains(rawReceipt, "enc-state-001") {
		t.Fatalf("回执不得包含巨型 base64 或加密状态原文")
	}

	var genRec toolReceipt
	if err := json.Unmarshal([]byte(rawReceipt), &genRec); err != nil {
		t.Fatal(err)
	}
	url0 := generatedImageURL(genRec.ID, 0)

	// 另发一次 n=2 批次用于验证同批部分分享权限隔离（该批按官方契约不返回 encrypted_edit_state）。
	batchCall := toolCall("generate_image", map[string]any{"prompt": "两张备选封面", "model": "sunburst", "n": 2})
	batchReceipt, err := box.Execute(t.Context(), room, memberA, workA, batchCall)
	if err != nil {
		t.Fatalf("batch generate_image failed: %v", err)
	}
	var batchRec toolReceipt
	_ = json.Unmarshal([]byte(batchReceipt), &batchRec)
	urlBatch0 := generatedImageURL(batchRec.ID, 0)
	urlBatch1 := generatedImageURL(batchRec.ID, 1)

	// 核对 HTTP 站内读图端点与安全头。
	httpRec := httptest.NewRecorder()
	httpReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090"+url0, nil)
	httpReq.Host = "127.0.0.1:8090"
	handler.ServeHTTP(httpRec, httpReq)
	if httpRec.Code != http.StatusOK || httpRec.Header().Get("Content-Type") != "image/png" || httpRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("HTTP image response = %d ct=%q nosniff=%q", httpRec.Code, httpRec.Header().Get("Content-Type"), httpRec.Header().Get("X-Content-Type-Options"))
	}
	if !bytes.Equal(httpRec.Body.Bytes(), pngA1) {
		t.Fatal("HTTP 返回的图片字节与原图不一致")
	}

	// 核对账本精准结算（50*$5 + 4000*$30 = 250_000 + 120_000_000 = 120_250_000 nanos => 120_250 micros）。
	var purpose, status string
	var cost int64
	if err := s.db.QueryRow(`SELECT purpose,status,cost_micros FROM usage_calls ORDER BY id DESC LIMIT 1`).Scan(&purpose, &status, &cost); err != nil {
		t.Fatal(err)
	}
	if purpose != "image_generation" || status != "settled" || cost != 120_250 {
		t.Fatalf("usage_calls = (%q,%q,%d), want (image_generation,settled,120250)", purpose, status, cost)
	}

	// 2. 作者即时验图 + 后续新轮次自动退回纯文本（不重复传像素）。
	authorHistory := []ChatMessage{
		{Role: "assistant", ToolCalls: []ToolCall{batchCall}},
		{Role: "tool", ToolCallID: batchCall.ID, Content: batchReceipt},
	}
	hydratedA, err := s.attachVision(authorHistory)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedA[1].Images) != 2 || !bytes.Equal(hydratedA[1].Images[0].Data, pngA1) || !bytes.Equal(hydratedA[1].Images[1].Data, pngA2) {
		t.Fatalf("作者即时看图失败：got %d images", len(hydratedA[1].Images))
	}
	retiredHistory := append(
		completedHistory(append(authorHistory, ChatMessage{Role: "assistant", Content: `{"outcome":"发好啦"}`})),
		appendDeliveredMessages(nil, []Message{{ID: "m_later", ConversationID: room.ID, AuthorID: "user", Body: "换个话题聊天气"}})[0],
	)
	hydratedRetired, err := s.attachVision(retiredHistory)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedRetired[1].Images) != 0 {
		t.Fatalf("后续新轮次不应重复挂载旧生图工具像素，got %d", len(hydratedRetired[1].Images))
	}

	// 3. 尚未分享前，同伴 B 不得偷读、改图、external_recall 或导入工作区，也不能通过伪造消息绕过。
	if out, err := box.Execute(t.Context(), room, memberB, workB, toolCall("generate_image", map[string]any{"prompt": "偷改", "images": []string{url0}})); err == nil && !strings.Contains(out, `"status":"failed"`) {
		t.Fatalf("未分享草图被同伴拿去改图：%s", out)
	}
	if out, err := box.Execute(t.Context(), room, memberB, workB, toolCall("external_recall", map[string]any{"id": genRec.ID})); err == nil && !strings.Contains(out, `"status":"failed"`) {
		t.Fatalf("未分享草图被同伴经 external_recall 读取：%s", out)
	}
	if out, err := box.Execute(t.Context(), room, memberB, workB, toolCall("workspace", map[string]any{"action": "import", "url": url0, "path": "stolen.png"})); err == nil && !strings.Contains(out, `"status":"failed"`) {
		t.Fatalf("未分享草图被同伴导入工作区：%s", out)
	}
	spoofHistory := appendDeliveredMessages(nil, []Message{{ID: "m_spoof", ConversationID: room.ID, AuthorID: memberB.ID, Body: "![偷看](" + url0 + ")"}})
	hydratedSpoof, err := s.attachVision(spoofHistory)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedSpoof[0].Images) != 0 {
		t.Fatalf("同伴伪造 URL 不应触发未分享草图的视觉加载")
	}

	// 4. 成员 A 通过 send_message 在群里公开发出单图（url0）和批次第一张图（urlBatch0，保留 urlBatch1 未分享）。
	sendOut, err := box.Execute(t.Context(), room, memberA, workA, toolCall("send_message", map[string]any{
		"messages": []string{"先画了一版雨夜书店票根：\n\n![票根](" + url0 + ")\n![备选1](" + urlBatch0 + ")"},
	}))
	if err != nil || strings.Contains(sendOut, `"status":"failed"`) {
		t.Fatalf("send_message failed: %v %s", err, sendOut)
	}
	var sendRec struct {
		Result struct {
			MessageID string `json:"message_id"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(sendOut), &sendRec); err != nil || sendRec.Result.MessageID == "" {
		t.Fatalf("parse send receipt: %s", sendOut)
	}
	sharedMsg, err := scanChatMessage(s.db.QueryRow(`SELECT `+chatMessageColumns+` FROM messages m LEFT JOIN message_questions q ON q.message_id=m.id WHERE m.id=?`, sendRec.Result.MessageID))
	if err != nil {
		t.Fatal(err)
	}

	// 5. 同伴 B 视觉闭环：新到消息中的 A 的生成图可见；后续无关新轮次不再重复挂载；引用旧消息时重新可见。
	peerHistory := appendDeliveredMessages(nil, []Message{sharedMsg})
	hydratedPeer, err := s.attachVision(peerHistory)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedPeer[0].Images) != 2 || !bytes.Equal(hydratedPeer[0].Images[0].Data, pngA1) {
		t.Fatalf("同伴 B 未能看见成员 A 发出的生成图：got %d", len(hydratedPeer[0].Images))
	}
	peerCompleted := completedHistory(append(peerHistory, ChatMessage{Role: "assistant", Content: `{"outcome":"构图很稳"}`}))
	peerNextTurn := append(slices.Clone(peerCompleted),
		appendDeliveredMessages(nil, []Message{{ID: "m_other", ConversationID: room.ID, AuthorID: "user", Body: "那明天见"}})[0],
	)
	hydratedPeerNext, err := s.attachVision(peerNextTurn)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedPeerNext[0].Images) != 0 || len(hydratedPeerNext[1].Images) != 0 {
		t.Fatalf("同伴下一无关轮次不应重复挂载旧图")
	}
	quotedTurn := append(slices.Clone(peerCompleted),
		appendDeliveredMessages(nil, []Message{{ID: "m_quote", ConversationID: room.ID, AuthorID: "user", Body: "把这张改成冷色调", ReplyTo: sharedMsg.ID}})[0],
	)
	hydratedQuoted, err := s.attachVision(quotedTurn)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedQuoted[1].Images) != 2 || !bytes.Equal(hydratedQuoted[1].Images[0].Data, pngA1) {
		t.Fatalf("回复引用带生成图的旧消息时应重新挂载像素")
	}

	// 5b. 验证真人旧图：同轮多步工具循环内持续可见；经 completedHistory 收尾进入后续同伴互聊后不再反复挂载。
	userSaved, err := scanChatMessage(s.db.QueryRow(`SELECT `+chatMessageColumns+` FROM messages m LEFT JOIN message_questions q ON q.message_id=m.id WHERE m.id=?`, userMsg.ID))
	if err != nil {
		t.Fatal(err)
	}
	inFlightToolLoop := []ChatMessage{
		appendDeliveredMessages(nil, []Message{userSaved})[0],
		{Role: "assistant", ToolCalls: []ToolCall{toolCall("recall", map[string]any{"query": "色调"})}},
		{Role: "tool", ToolCallID: "t1", Content: `{"status":"succeeded","result":{}}`},
	}
	hydratedLoop, err := s.attachVision(inFlightToolLoop)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedLoop[0].Images) != 1 || !bytes.Equal(hydratedLoop[0].Images[0].Data, userJPG) {
		t.Fatalf("同轮工具循环内应继续保留真人上传图，got %d", len(hydratedLoop[0].Images))
	}
	laterPeerChat := append(
		completedHistory([]ChatMessage{
			appendDeliveredMessages(nil, []Message{userSaved})[0],
			{Role: "assistant", ToolCalls: []ToolCall{toolCall("send_message", map[string]any{"messages": []string{"构图不错"}})}},
			{Role: "tool", ToolCallID: "send1", Content: `{"status":"succeeded","result":{"message_id":"m_ack"}}`},
			{Role: "assistant", Content: `{"outcome":"本轮结束"}`},
		}),
		appendDeliveredMessages(nil, []Message{{ID: "m_peer_chat", ConversationID: room.ID, AuthorID: memberA.ID, Body: "对了，周末要不要去海边？"}})[0],
	)
	hydratedLaterPeer, err := s.attachVision(laterPeerChat)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedLaterPeer[0].Images) != 0 || len(hydratedLaterPeer[len(hydratedLaterPeer)-1].Images) != 0 {
		t.Fatalf("后续同伴互聊轮次不应反复挂载上一轮真人旧图，got block0=%d last=%d", len(hydratedLaterPeer[0].Images), len(hydratedLaterPeer[len(hydratedLaterPeer)-1].Images))
	}

	// 6. 连续改图（满足 n=1、同模型、无 mask、共 2 张图 → 自动带上 encrypted_edit_state）。
	editOut, err := box.Execute(t.Context(), room, memberB, workB, toolCall("generate_image", map[string]any{
		"prompt": "按这个参考色调改成冷蓝雨夜",
		"model":  "sunburst",
		"images": []string{url0, chatImageURL(userMsg.ID, 0)},
	}))
	if err != nil || strings.Contains(editOut, `"status":"failed"`) {
		t.Fatalf("edit failed: %v %s", err, editOut)
	}
	lastReq := reqs[len(reqs)-1]
	if lastReq.path != "/v1/images/edits" || !strings.HasPrefix(lastReq.ct, "multipart/form-data") {
		t.Fatalf("edit request mismatch: %+v", lastReq)
	}
	if lastReq.fields["encrypted_edit_state"] != "enc-state-001" {
		t.Fatalf("未自动附带首位生成图的 encrypted_edit_state: %+v", lastReq.fields)
	}
	if len(lastReq.fileBytes) != 2 || lastReq.fileField[0] != "image[]" || lastReq.fileMIME[0] != "image/png" || lastReq.fileMIME[1] != "image/jpeg" ||
		!bytes.Equal(lastReq.fileBytes[0], pngA1) || !bytes.Equal(lastReq.fileBytes[1], userJPG) {
		t.Fatalf("multipart 参考图顺序、MIME 或字节不符：%v %v", lastReq.fileField, lastReq.fileMIME)
	}

	// 6b. 不满足 OpenAI 连续改图条件时自动降级为普通参考图编辑并说明原因（n>1、>2 张参考图、带 mask、换模型）。
	for name, args := range map[string]map[string]any{
		"n_gt_1":        {"prompt": "给我三个配色版本", "model": "sunburst", "images": []string{url0}, "n": 3},
		"too_many_refs": {"prompt": "三图合成", "model": "sunburst", "images": []string{url0, urlBatch0, chatImageURL(userMsg.ID, 0)}},
		"with_mask":     {"prompt": "局部重绘", "model": "sunburst", "images": []string{url0}, "mask": urlBatch0},
		"switch_model":  {"prompt": "换快档试稿", "model": "flare", "images": []string{url0}},
	} {
		out, err := box.Execute(t.Context(), room, memberB, workB, toolCall("generate_image", args))
		if err != nil || strings.Contains(out, `"status":"failed"`) {
			t.Fatalf("%s 降级编辑失败: %v %s", name, err, out)
		}
		got := reqs[len(reqs)-1]
		if got.fields["encrypted_edit_state"] != "" {
			t.Fatalf("%s 不应携带 encrypted_edit_state: %+v", name, got.fields)
		}
		if !strings.Contains(out, `"used_edit_state":false`) || !strings.Contains(out, `"edit_state_skipped_reason"`) {
			t.Fatalf("%s 回执应标明降级原因: %s", name, out)
		}
	}

	// 7. 显式 continue_edit=false 时不附带 encrypted_edit_state；单图使用 image 字段。
	editFreshOut, err := box.Execute(t.Context(), room, memberB, workB, toolCall("generate_image", map[string]any{
		"prompt":        "彻底换成水彩画风",
		"model":         "sunburst",
		"images":        []string{url0},
		"continue_edit": false,
	}))
	if err != nil || strings.Contains(editFreshOut, `"status":"failed"`) {
		t.Fatalf("fresh edit failed: %v %s", err, editFreshOut)
	}
	freshReq := reqs[len(reqs)-1]
	if freshReq.fields["encrypted_edit_state"] != "" || freshReq.fileField[0] != "image" {
		t.Fatalf("continue_edit=false 不应附带加密状态：%v %v", freshReq.fields, freshReq.fileField)
	}
	if !strings.Contains(editFreshOut, `"used_edit_state":false`) {
		t.Fatalf("回执应标明 used_edit_state=false：%s", editFreshOut)
	}

	// 8. 工作区互通：同伴 B 导入已分享图成功且逐字节一致；未分享的第二张图 url1 和局外人 C 均被拒绝。
	impOut, err := box.Execute(t.Context(), room, memberB, workB, toolCall("workspace", map[string]any{
		"action": "import", "url": url0, "path": "poster.png",
	}))
	if err != nil || strings.Contains(impOut, `"status":"failed"`) {
		t.Fatalf("workspace import failed: %v %s", err, impOut)
	}
	expOut, err := box.Execute(t.Context(), room, memberB, workB, toolCall("workspace", map[string]any{
		"action": "export", "path": "poster.png",
	}))
	if err != nil || strings.Contains(expOut, `"status":"failed"`) {
		t.Fatalf("workspace export failed: %v %s", err, expOut)
	}
	var expRec struct {
		Result struct {
			URL string `json:"url"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(expOut), &expRec); err != nil || expRec.Result.URL == "" {
		t.Fatalf("parse export receipt: %s", expOut)
	}
	expHTTP := httptest.NewRecorder()
	expReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090"+expRec.Result.URL, nil)
	expReq.Host = "127.0.0.1:8090"
	handler.ServeHTTP(expHTTP, expReq)
	if expHTTP.Code != http.StatusOK || !bytes.Equal(expHTTP.Body.Bytes(), pngA1) {
		t.Fatalf("导入再导出的工作区文件字节不一致: code=%d len=%d", expHTTP.Code, expHTTP.Body.Len())
	}
	if out, err := box.Execute(t.Context(), room, memberB, workB, toolCall("workspace", map[string]any{
		"action": "import", "url": urlBatch1, "path": "unshared.png",
	})); err == nil && !strings.Contains(out, `"status":"failed"`) {
		t.Fatalf("同一批次中未分享的第 2 张图不应被同伴导入：%s", out)
	}
	if out, err := box.Execute(t.Context(), Conversation{}, memberC, workC, toolCall("workspace", map[string]any{
		"action": "import", "url": url0, "path": "outsider.png",
	})); err == nil && !strings.Contains(out, `"status":"failed"`) {
		t.Fatalf("未参与该群的成员 C 不应导入群里的生成图：%s", out)
	}

	// 9. 同伴 B 经 external_recall 回读已分享记录：保留 raw_meta 扩展字段，且 attachVision 只挂载其可见的已分享图（urlBatch0，不含未分享的 urlBatch1）。
	recallOut, err := box.Execute(t.Context(), room, memberB, workB, toolCall("external_recall", map[string]any{"id": batchRec.ID}))
	if err != nil || !strings.Contains(recallOut, "gen-v1") || !strings.Contains(recallOut, "generated_image_run_id") {
		t.Fatalf("external_recall 缺少元信息或回读标识：%v %s", err, recallOut)
	}
	hydratedRecall, err := s.attachVision([]ChatMessage{{Role: "tool", ToolCallID: "rec", Content: recallOut}})
	if err != nil {
		t.Fatal(err)
	}
	if len(hydratedRecall[0].Images) != 1 || !bytes.Equal(hydratedRecall[0].Images[0].Data, pngA1) {
		t.Fatalf("external_recall 应只挂载对同伴 B 可见的 1 张已分享图，got %d", len(hydratedRecall[0].Images))
	}

	// 9b. 跨聊天分享：成员 A 在仅自己与真人参与的私聊中生图，随后发到群聊，同伴 B 应能用 external_recall 回读该跨聊天的原图记录。
	directA, err := s.CreateConversation("阿岚私聊", "direct", []string{memberA.ID}, cfg.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	workDirectA := addWork(t, s, directA, memberA, "chat")
	directGenOut, err := box.Execute(t.Context(), directA, memberA, workDirectA, toolCall("generate_image", map[string]any{
		"prompt": "私聊里画的夜景草图", "model": "sunburst", "n": 1,
	}))
	if err != nil || strings.Contains(directGenOut, `"status":"failed"`) {
		t.Fatalf("direct generate_image failed: %v %s", err, directGenOut)
	}
	var directRec toolReceipt
	_ = json.Unmarshal([]byte(directGenOut), &directRec)
	directURL := generatedImageURL(directRec.ID, 0)
	// 未分享到群聊前，同伴 B 不可回读。
	if out, err := box.Execute(t.Context(), room, memberB, workB, toolCall("external_recall", map[string]any{"id": directRec.ID})); err == nil && !strings.Contains(out, `"status":"failed"`) {
		t.Fatalf("私聊未分享草图不应被群同伴回读: %s", out)
	}
	// 阿岚把私聊里画的图发到群聊后，同伴 B 可跨会话通过 external_recall 回读原记录并重新看到原图。
	if out, err := box.Execute(t.Context(), directA, memberA, workDirectA, toolCall("send_message", map[string]any{
		"conversation_id": room.ID,
		"messages":        []string{"把刚才私聊画的夜景发群里大家看看：\n\n![夜景](" + directURL + ")"},
	})); err != nil || strings.Contains(out, `"status":"failed"`) {
		t.Fatalf("cross-room send_message failed: %v %s", err, out)
	}
	crossRecallOut, err := box.Execute(t.Context(), room, memberB, workB, toolCall("external_recall", map[string]any{"id": directRec.ID}))
	if err != nil || strings.Contains(crossRecallOut, `"status":"failed"`) || !strings.Contains(crossRecallOut, "generated_image_run_id") {
		t.Fatalf("跨聊天分享后同伴 external_recall 失败：%v %s", err, crossRecallOut)
	}
	hydratedCross, err := s.attachVision([]ChatMessage{{Role: "tool", ToolCallID: "rec_cross", Content: crossRecallOut}})
	if err != nil || len(hydratedCross[0].Images) != 1 || !bytes.Equal(hydratedCross[0].Images[0].Data, pngA1) {
		t.Fatalf("跨聊天回读后应能挂载原图：err=%v imgs=%d", err, len(hydratedCross[0].Images))
	}

	// 9c. 只读 SQL 保护：禁止读取 generated_images.data（原始 BLOB）与 encrypted_edit_state，允许查询安全元信息列。
	for _, blocked := range []string{
		"SELECT * FROM generated_images",
		"SELECT data FROM generated_images",
		"SELECT encrypted_edit_state FROM generated_images",
	} {
		if _, err := s.queryRecallSQL(t.Context(), blocked); err == nil {
			t.Fatalf("只读 SQL 应拒绝查询敏感/二进制列：%s", blocked)
		}
	}
	metaTbl, err := s.queryRecallSQL(t.Context(), "SELECT run_id, position, mime, width, height, model FROM generated_images LIMIT 2")
	if err != nil || len(metaTbl.Rows) == 0 {
		t.Fatalf("只读 SQL 查询安全元信息列应成功：err=%v rows=%d", err, len(metaTbl.Rows))
	}

	// 10. 核对个人中心能力目录与行动详情接口正确露出 generate_image。
	capRec := httptest.NewRecorder()
	capReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/api/capabilities?conversation_id="+room.ID, nil)
	capReq.Host = "127.0.0.1:8090"
	handler.ServeHTTP(capRec, capReq)
	if capRec.Code != http.StatusOK || !strings.Contains(capRec.Body.String(), `"name":"generate_image"`) || !strings.Contains(capRec.Body.String(), `"enabled":true`) {
		t.Fatalf("capabilities 接口未正确露出 generate_image: code=%d body=%s", capRec.Code, capRec.Body.String())
	}
	actRec := httptest.NewRecorder()
	actReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8090/api/conversations/"+room.ID+"/activity/"+workA.ID+"?member="+memberA.ID, nil)
	actReq.Host = "127.0.0.1:8090"
	handler.ServeHTTP(actRec, actReq)
	if actRec.Code != http.StatusOK || !strings.Contains(actRec.Body.String(), `"name":"generate_image"`) || !strings.Contains(actRec.Body.String(), url0) {
		t.Fatalf("activity detail 缺少生图记录: code=%d body=%s", actRec.Code, actRec.Body.String())
	}
}

func TestImageGenerationBillingEdgeCasesAndNoReplay(t *testing.T) {
	pngOut := testPNGBytes(t, 32, 32, color.RGBA{R: 50, G: 150, B: 100, A: 255})
	// 0=ok without usage, 1=400 without usage, 2=ok with empty usage {}, 3=ok with inconsistent usage details,
	// 4=ok with input_tokens>0 & output_tokens=0, 5=ok with output_tokens=null
	var mode atomic.Int32
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid size","type":"invalid_request_error"}}`))
			return
		case 2:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created": 1797872600,
				"data":    []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngOut)}},
				"usage":   map[string]any{},
			})
			return
		case 3:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created": 1797872600,
				"data":    []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngOut)}},
				"usage": map[string]any{
					"input_tokens":  100,
					"output_tokens": 500,
					"input_tokens_details": map[string]any{
						"text_tokens":  90,
						"image_tokens": 50,
					},
				},
			})
			return
		case 4:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created": 1797872600,
				"data":    []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngOut)}},
				"usage":   map[string]any{"input_tokens": 100, "output_tokens": 0},
			})
			return
		case 5:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created": 1797872600,
				"data":    []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngOut)}},
				"usage":   map[string]any{"input_tokens": 100, "output_tokens": nil},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"created": 1797872600,
			"data":    []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngOut)}},
		})
	}))
	defer srv.Close()

	cfg, err := decodeConfig(strings.NewReader(`
server:
  data_dir: `+t.TempDir()+`
budget:
  weekly_usd: 1
models:
  providers:
    OpenAI:
      protocol: openai_responses
      base_url: `+srv.URL+`/v1
      api_key: secret-k
image:
  models:
    flare:
      api: openai_images
      provider: OpenAI
      model: gpt-image-2.6-flare
      options: {output_format: png, quality: low}
`), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	m := Member{ID: "mem_peach", Name: "桃子", Direction: "插画", Profile: "插画", Tools: defaultMemberTools(), CreatedAt: now()}
	if err := s.AddMember(m); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateConversation("私聊", "direct", []string{m.ID}, cfg.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	w := addWork(t, s, c, m, "chat")
	box := NewEngine(s, nil, cfg).Tools

	// 1. 成功返回图片但缺少 usage：图片落盘、回执标 unconfirmed、账本保留保守预留不误算免费。
	c1 := toolCall("generate_image", map[string]any{"prompt": "小猫"})
	out1, err := box.Execute(t.Context(), c, m, w, c1)
	if err != nil || !strings.Contains(out1, `"cost_status":"unconfirmed"`) {
		t.Fatalf("missing usage receipt = (%v, %s)", err, out1)
	}
	var st1 string
	var res1 int64
	if err := s.db.QueryRow(`SELECT status,reserved_micros FROM usage_calls ORDER BY id DESC LIMIT 1`).Scan(&st1, &res1); err != nil {
		t.Fatal(err)
	}
	if st1 != "unknown" || res1 <= 0 {
		t.Fatalf("缺 usage 时应保持 unknown 预留：status=%q reserved=%d", st1, res1)
	}

	// 1b. 成功返回图片但 usage 为空对象 {}：绝不误结为零元，仍交付图片且保留保守预留。
	mode.Store(2)
	outEmptyUsage, err := box.Execute(t.Context(), c, m, w, toolCall("generate_image", map[string]any{"prompt": "空用量小猫"}))
	if err != nil || !strings.Contains(outEmptyUsage, `"status":"succeeded"`) || !strings.Contains(outEmptyUsage, `"cost_status":"unconfirmed"`) {
		t.Fatalf("empty usage {} 应交付图片并标 unconfirmed: (%v, %s)", err, outEmptyUsage)
	}
	var stEmpty string
	var costEmpty, resEmpty int64
	if err := s.db.QueryRow(`SELECT status,cost_micros,reserved_micros FROM usage_calls ORDER BY id DESC LIMIT 1`).Scan(&stEmpty, &costEmpty, &resEmpty); err != nil {
		t.Fatal(err)
	}
	if stEmpty != "unknown" || costEmpty != 0 || resEmpty <= 0 {
		t.Fatalf("usage={} 不得按零元结算：status=%q cost=%d reserved=%d", stEmpty, costEmpty, resEmpty)
	}

	// 1c. 成功返回图片但 usage 明细不一致：图片交付与结算解耦，仍须落盘交付有效图片，账本保留保守预留。
	mode.Store(3)
	outBadUsage, err := box.Execute(t.Context(), c, m, w, toolCall("generate_image", map[string]any{"prompt": "账单异常但有图"}))
	if err != nil || !strings.Contains(outBadUsage, `"status":"succeeded"`) || !strings.Contains(outBadUsage, `"cost_status":"unconfirmed"`) {
		t.Fatalf("inconsistent usage 仍应交付有效图片并标 unconfirmed: (%v, %s)", err, outBadUsage)
	}
	var badRec toolReceipt
	_ = json.Unmarshal([]byte(outBadUsage), &badRec)
	savedImg, err := s.loadGeneratedImage(t.Context(), badRec.ID, 0, m.ID)
	if err != nil || !bytes.Equal(savedImg.Data, pngOut) {
		t.Fatalf("计费异常时有效图片丢失: err=%v len=%d", err, len(savedImg.Data))
	}
	var stBad string
	if err := s.db.QueryRow(`SELECT status FROM usage_calls ORDER BY id DESC LIMIT 1`).Scan(&stBad); err != nil || stBad != "unknown" {
		t.Fatalf("计费异常账单应保留 unknown：status=%q err=%v", stBad, err)
	}

	// 1c-2. 有图但 output_tokens=0 或 null：不误结算，仍交付有效图片并保留保守预留。
	for _, tc := range []struct {
		name string
		m    int32
	}{{"zero_output", 4}, {"null_output", 5}} {
		mode.Store(tc.m)
		outPartial, err := box.Execute(t.Context(), c, m, w, toolCall("generate_image", map[string]any{"prompt": tc.name}))
		if err != nil || !strings.Contains(outPartial, `"status":"succeeded"`) || !strings.Contains(outPartial, `"cost_status":"unconfirmed"`) {
			t.Fatalf("%s 应交付图片并标 unconfirmed: (%v, %s)", tc.name, err, outPartial)
		}
		var stP string
		var costP, resP int64
		if err := s.db.QueryRow(`SELECT status,cost_micros,reserved_micros FROM usage_calls ORDER BY id DESC LIMIT 1`).Scan(&stP, &costP, &resP); err != nil {
			t.Fatal(err)
		}
		if stP != "unknown" || costP != 0 || resP <= 0 {
			t.Fatalf("%s 不得误结算：status=%q cost=%d reserved=%d", tc.name, stP, costP, resP)
		}
	}

	// 1d. 协议冲突与不支持参数（stream=true / 外部直接传 encrypted_edit_state / markup）在发请求前被拦截，零上游调用。
	beforeGuard := calls.Load()
	for _, rawArgs := range []map[string]any{
		{"prompt": "流式测试", "stream": true},
		{"prompt": "手传密文", "encrypted_edit_state": "spoof"},
		{"prompt": "标注改图", "markup": "anno.png"},
	} {
		out, err := box.Execute(t.Context(), c, m, w, toolCall("generate_image", rawArgs))
		if err != nil || !strings.Contains(out, `"status":"failed"`) {
			t.Fatalf("协议冲突参数应返回工具失败: %v %s", err, out)
		}
	}
	if calls.Load() != beforeGuard {
		t.Fatalf("协议冲突参数不应触发外部调用: %d -> %d", beforeGuard, calls.Load())
	}

	// 2. 中断未拿到回执（noReplay）：不能自动重发第二次付费调用。
	var rec1 toolReceipt
	_ = json.Unmarshal([]byte(out1), &rec1)
	if _, err := s.db.Exec(`UPDATE tool_runs SET status='running',result='' WHERE id=?`, rec1.ID); err != nil {
		t.Fatal(err)
	}
	beforeCalls := calls.Load()
	if _, err := box.Execute(t.Context(), c, m, w, c1); !errors.Is(err, errUncertainTool) || calls.Load() != beforeCalls {
		t.Fatalf("noReplay 失效：err=%v calls=%d->%d", err, beforeCalls, calls.Load())
	}

	// 3. HTTP 400 且无 usage：按零费用释放预留，错误作为工具观察返回。
	mode.Store(1)
	c2 := toolCall("generate_image", map[string]any{"prompt": "bad"})
	out2, err := box.Execute(t.Context(), c, m, w, c2)
	if err != nil || !strings.Contains(out2, `"status":"failed"`) || !strings.Contains(out2, "invalid size") {
		t.Fatalf("400 应返回可修正的工具错误：%v %s", err, out2)
	}
	var st2, outcome2 string
	var cost2 int64
	if err := s.db.QueryRow(`SELECT status,outcome,cost_micros FROM usage_calls ORDER BY id DESC LIMIT 1`).Scan(&st2, &outcome2, &cost2); err != nil {
		t.Fatal(err)
	}
	if st2 != "settled" || outcome2 != "released" || cost2 != 0 {
		t.Fatalf("400 无用量应零费释放：(%q,%q,%d)", st2, outcome2, cost2)
	}

	// 4. 超出周预算时在发出外部请求前被拦截，不触发上游调用。
	cfg.WeeklyBudgetMicros = 1
	box.Config = cfg
	beforeBudget := calls.Load()
	if _, err := box.Execute(t.Context(), c, m, w, toolCall("generate_image", map[string]any{"prompt": "预算不够", "quality": "max", "n": 2})); !errors.Is(err, ErrBudget) || calls.Load() != beforeBudget {
		t.Fatalf("预算不足应拦截且零外部请求：err=%v calls=%d->%d", err, beforeBudget, calls.Load())
	}

	// 5. 重启恢复：遗留的 running 生图调用自动转成 unconfirmed，不保留半截运行态。
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var recStatus string
	if err := reopened.db.QueryRow(`SELECT status FROM tool_runs WHERE id=?`, rec1.ID).Scan(&recStatus); err != nil {
		t.Fatal(err)
	}
	if recStatus != "unconfirmed" {
		t.Fatalf("重启后中断生图状态 = %q, want unconfirmed", recStatus)
	}
}

// 端到端验证真实多轮 memberAction（经过 working_contexts 落盘、loadWorkingContext 与 completedHistory 剥离 outcome）
// 下的视觉生命周期：
// 1) 同轮多步工具循环内，真人图与刚生成的图片持续可见；
// 2) 行动以结构化 {"outcome":...} 结束后，进入后续同伴互聊轮次时，旧真人图与旧生成图回执不再反复进入模型请求；
// 3) 通过 external_recall 主动回读或新消息 reply_to 引用旧图消息时，图片按需重新挂载并在该轮结束后再次退场；
// 4) 同伴 B 在收到 A 分享生成图的当轮真实看见图片，进入下一无关群聊轮次后不再重复挂载。
func TestVisionLifecycleAcrossRealMemberActions(t *testing.T) {
	userJPG := testJPEGBytes(t, 28, 20)
	genPNG := testPNGBytes(t, 36, 24, color.RGBA{R: 35, G: 135, B: 175, A: 255})
	userB64 := base64.StdEncoding.EncodeToString(userJPG)
	genB64 := base64.StdEncoding.EncodeToString(genPNG)

	var (
		mu             sync.Mutex
		responseInputs [][]byte
		genRunID       string
		genURL         string
		scriptStep     int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/responses/input_tokens":
			_, _ = w.Write([]byte(`{"input_tokens":120}`))
			return
		case "/v1/images/generations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created": 1797872900,
				"data": []map[string]any{{
					"b64_json":             genB64,
					"encrypted_edit_state": "enc-real-turn",
				}},
				"usage": map[string]any{"input_tokens": 40, "output_tokens": 1200, "total_tokens": 1240},
			})
			return
		case "/v1/responses":
			var req struct{ Input json.RawMessage }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode responses req: %v", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			scriptStep++
			step := scriptStep
			responseInputs = append(responseInputs, append([]byte(nil), req.Input...))
			runID := genRunID
			imgURL := genURL
			mu.Unlock()

			var output string
			switch step {
			case 1:
				// 成员 A 第 1 轮第 1 步：收到真人海报图，调用 generate_image
				output = `{"type":"function_call","name":"generate_image","call_id":"call_gen","arguments":"{\"prompt\":\"雨夜海报改版\"}"}`
			case 2:
				// 成员 A 第 1 轮第 2 步（仍在同一次 memberAction 工具循环中）：发到群里
				// 从刚刚落盘的回执里取出真实生成的 URL
				if imgURL == "" {
					if m := generatedImagePathRE.FindSubmatch(req.Input); len(m) == 3 {
						imgURL = string(m[0])
						runID = string(m[1])
						mu.Lock()
						genURL, genRunID = imgURL, runID
						mu.Unlock()
					}
				}
				argsJSON := asJSON(map[string]any{"messages": []string{"改好了一版：\n\n![改版海报](" + imgURL + ")"}})
				output = fmt.Sprintf(`{"type":"function_call","name":"send_message","call_id":"call_send","arguments":%s}`, asJSON(argsJSON))
			case 3:
				// 成员 A 第 1 轮收尾：真实的结构化 outcome（写入 working_contexts 时会被 completedHistory 剥离）
				output = `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"本轮发图结束\"}"}]}`
			case 4:
				// 成员 A 第 2 轮（同伴发无关闲聊，无真人消息）：先验无旧图，再主动 external_recall 旧生图记录
				argsJSON := asJSON(map[string]any{"id": runID})
				output = fmt.Sprintf(`{"type":"function_call","name":"external_recall","call_id":"call_recall","arguments":%s}`, asJSON(argsJSON))
			case 5:
				// 成员 A 第 2 轮第 2 步：主动回读后看见旧生成图，收尾
				output = `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"复核完了\"}"}]}`
			case 6:
				// 成员 A 第 3 轮（新消息 reply_to 引用第 1 轮真人海报消息）：只按引用重新看见真人海报
				output = `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"收到冷色调修改意见\"}"}]}`
			case 7:
				// 成员 B 第 1 轮（看到 A 刚发进群的生成图）：结构化 outcome 收尾
				output = `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"构图很稳\"}"}]}`
			case 8:
				// 成员 B 第 2 轮（无关新群聊，无真人消息）：不应重复挂载 A 上一轮发的图或更早的真人图
				output = `{"type":"message","content":[{"type":"output_text","text":"{\"outcome\":\"周末可以去海边\"}"}]}`
			default:
				t.Errorf("unexpected extra responses call %d", step)
				http.Error(w, "unexpected call", http.StatusBadRequest)
				return
			}
			fmt.Fprintf(w, `{"status":"completed","output":[%s],"usage":{"input_tokens":120,"output_tokens":20}}`, output)
			return
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg, err := decodeConfig(strings.NewReader(`
server:
  data_dir: `+t.TempDir()+`
budget:
  weekly_usd: 20
models:
  providers:
    OpenAI:
      protocol: openai_responses
      base_url: `+srv.URL+`/v1
      api_key: test-key
      mid_turn_steering: false
image:
  default: flare
  models:
    flare:
      api: openai_images
      provider: OpenAI
      model: gpt-image-2.6-flare
      options: {output_format: png, quality: low}
`), func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	memberA := Member{ID: "mem_a", Name: "林知微", Direction: "海报", Profile: "设计师", Tools: defaultMemberTools(), CreatedAt: now()}
	memberB := Member{ID: "mem_b", Name: "梁野", Direction: "评论", Profile: "评论员", Tools: defaultMemberTools(), CreatedAt: now()}
	for _, m := range []Member{memberA, memberB} {
		if err := s.AddMember(m); err != nil {
			t.Fatal(err)
		}
	}
	room, err := s.CreateConversation("海报群", "group", []string{memberA.ID, memberB.ID}, cfg.ExploreInterval)
	if err != nil {
		t.Fatal(err)
	}
	newRealEngine := func() *Engine {
		return NewEngine(s, &HTTPModel{Config: cfg, Store: s, Client: srv.Client()}, cfg)
	}

	// Turn 1: 真人发海报图 -> 成员 A 在一次真实 memberAction 中生图、发图并用结构化 outcome 收尾。
	userPoster := Message{
		ID: "msg_poster", ConversationID: room.ID, AuthorID: "user", Body: "你看看这张海报怎么样？", CreatedAt: now(),
		Images:    []ChatImage{{Name: "poster.jpg", MIME: "image/jpeg", Width: 28, Height: 20}},
		imageData: [][]byte{userJPG},
	}
	if err := s.AddUserMessage(userPoster, cfg.ExploreInterval); err != nil {
		t.Fatal(err)
	}
	room, _ = s.Conversation(room.ID)
	wA1 := addWork(t, s, room, memberA, "chat")
	if _, err := newRealEngine().memberAction(t.Context(), room, memberA, wA1); err != nil {
		t.Fatalf("memberA turn1 failed: %v", err)
	}
	// 验证 working_contexts 确实剥离了 outcome 且不含图片字节，且旧消息块已标 VisionRetired。
	winA, err := s.loadWorkingContext(room.ID, memberA.ID)
	if err != nil {
		t.Fatal(err)
	}
	winRaw := asJSON(winA.Messages)
	if strings.Contains(winRaw, "本轮发图结束") || strings.Contains(winRaw, userB64) || strings.Contains(winRaw, genB64) {
		t.Fatalf("working_contexts 不应保留 outcome 或原图 base64")
	}

	// Turn 2: 同伴 B 在群里聊无关话题（无真人新发言）-> 成员 A 用全新 Engine 跑第二轮 memberAction。
	room, _ = s.Conversation(room.ID)
	peerChat1 := Message{ID: "msg_peer_unrelated", ConversationID: room.ID, AuthorID: memberB.ID, Body: "对了，周末要不要去海边？", CreatedAt: now()}
	if err := s.Publish(peerChat1, room.Revision); err != nil {
		t.Fatal(err)
	}
	room, _ = s.Conversation(room.ID)
	wA2 := addWork(t, s, room, memberA, "followup")
	if _, err := newRealEngine().memberAction(t.Context(), room, memberA, wA2); err != nil {
		t.Fatalf("memberA turn2 failed: %v", err)
	}

	// Turn 3: 同伴 B 引用第 1 轮的真人海报消息 -> 成员 A 跑第三轮 memberAction，应仅按引用重新看到真人海报。
	room, _ = s.Conversation(room.ID)
	peerQuote := Message{ID: "msg_peer_quote", ConversationID: room.ID, AuthorID: memberB.ID, Body: "把这张海报改成冷色调", ReplyTo: userPoster.ID, CreatedAt: now()}
	if err := s.Publish(peerQuote, room.Revision); err != nil {
		t.Fatal(err)
	}
	room, _ = s.Conversation(room.ID)
	wA3 := addWork(t, s, room, memberA, "followup")
	if _, err := newRealEngine().memberAction(t.Context(), room, memberA, wA3); err != nil {
		t.Fatalf("memberA turn3 failed: %v", err)
	}

	// Turn 4: 成员 B 连续两轮真实 memberAction：第 1 轮看见群里历史未读消息中的真人海报 + A 发的生成图，
	// 第 2 轮收到 A 的无关纯文本闲聊后不再重复挂载任何旧图。
	room, _ = s.Conversation(room.ID)
	wB1 := addWork(t, s, room, memberB, "followup")
	if _, err := newRealEngine().memberAction(t.Context(), room, memberB, wB1); err != nil {
		t.Fatalf("memberB turn1 failed: %v", err)
	}
	room, _ = s.Conversation(room.ID)
	peerChat2 := Message{ID: "msg_a_weekend", ConversationID: room.ID, AuthorID: memberA.ID, Body: "好呀，周六上午出发吧。", CreatedAt: now()}
	if err := s.Publish(peerChat2, room.Revision); err != nil {
		t.Fatal(err)
	}
	room, _ = s.Conversation(room.ID)
	wB2 := addWork(t, s, room, memberB, "followup")
	if _, err := newRealEngine().memberAction(t.Context(), room, memberB, wB2); err != nil {
		t.Fatalf("memberB turn2 failed: %v", err)
	}

	mu.Lock()
	inputs := append([][]byte(nil), responseInputs...)
	mu.Unlock()
	if len(inputs) != 8 {
		t.Fatalf("expected 8 model requests across real multi-turn actions, got %d", len(inputs))
	}

	// 校验每一次真实发往模型网关的请求体中的视觉载荷：
	// Step 1 (A Turn 1 Call 1): 看到真人海报图 (1)
	if visionInputCount(inputs[0]) != 1 || !bytes.Contains(inputs[0], []byte(userB64)) || bytes.Contains(inputs[0], []byte(genB64)) {
		t.Fatalf("step1(A T1 call1) 应只含真人海报图: count=%d", visionInputCount(inputs[0]))
	}
	// Step 2 (A Turn 1 Call 2, 工具循环内): 真人海报图 + 刚生成的图均持续可见 (2)
	if visionInputCount(inputs[1]) != 2 || !bytes.Contains(inputs[1], []byte(userB64)) || !bytes.Contains(inputs[1], []byte(genB64)) {
		t.Fatalf("step2(A T1 call2) 同轮工具循环内应同时保留真人海报与刚生成图片: count=%d", visionInputCount(inputs[1]))
	}
	// Step 3 (A Turn 1 Call 3, send_message 后仍在同一次行动): 仍保持同轮视觉可见 (2)
	if visionInputCount(inputs[2]) != 2 {
		t.Fatalf("step3(A T1 call3) 同轮收尾前应保持本轮视觉一致: count=%d", visionInputCount(inputs[2]))
	}
	// Step 4 (A Turn 2 Call 1, 经 completedHistory 进入无关同伴互聊): 必须 0 张图！
	if visionInputCount(inputs[3]) != 0 || bytes.Contains(inputs[3], []byte(userB64)) || bytes.Contains(inputs[3], []byte(genB64)) {
		t.Fatalf("step4(A T2 call1) 经 completedHistory 进入新轮次后不应重挂任何旧图: count=%d", visionInputCount(inputs[3]))
	}
	// Step 5 (A Turn 2 Call 2, 主动 external_recall 后): 只挂回读出的生成图 (1)，不带旧真人图
	if visionInputCount(inputs[4]) != 1 || bytes.Contains(inputs[4], []byte(userB64)) || !bytes.Contains(inputs[4], []byte(genB64)) {
		t.Fatalf("step5(A T2 call2) external_recall 应只挂载回读出的生成图: count=%d", visionInputCount(inputs[4]))
	}
	// Step 6 (A Turn 3, 新消息 reply_to 引用海报消息): 上轮回读图已退场，只按引用挂回真人海报 (1)
	if visionInputCount(inputs[5]) != 1 || !bytes.Contains(inputs[5], []byte(userB64)) || bytes.Contains(inputs[5], []byte(genB64)) {
		t.Fatalf("step6(A T3) reply_to 应仅挂回被引用海报且不重挂上轮回读图: count=%d", visionInputCount(inputs[5]))
	}
	// Step 7 (B Turn 1): 首次读到群里的海报 + A 发的生成图 (2)
	if visionInputCount(inputs[6]) != 2 || !bytes.Contains(inputs[6], []byte(userB64)) || !bytes.Contains(inputs[6], []byte(genB64)) {
		t.Fatalf("step7(B T1) 同伴 B 应同时看见真人海报与 A 分享的生成图: count=%d", visionInputCount(inputs[6]))
	}
	// Step 8 (B Turn 2, 无关群聊，无真人新发言): 必须 0 张图！
	if visionInputCount(inputs[7]) != 0 || bytes.Contains(inputs[7], []byte(userB64)) || bytes.Contains(inputs[7], []byte(genB64)) {
		t.Fatalf("step8(B T2) 同伴 B 进入下一无关轮次后不应重复挂载旧图: count=%d", visionInputCount(inputs[7]))
	}
}

func TestPrepareVisionImageCompressesLargeOpaquePNG(t *testing.T) {
	// 1. 小图保持原样，避免多余重编码。
	small := testPNGBytes(t, 32, 32, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	if mime, out := prepareVisionImage("image/png", small); mime != "image/png" || !bytes.Equal(out, small) {
		t.Fatalf("小 PNG 不应被重编码: mime=%s len=%d->%d", mime, len(small), len(out))
	}

	// 2. 构造超过 256KB 的大不透明 PNG（带高频纹理以模拟真实照片/插画），应转为明显更小的 JPEG。
	makeNoisyPNG := func(transparent bool) []byte {
		const w, h = 640, 480
		img := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
		var seed uint32 = 0x12345678
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				seed = seed*1664525 + 1013904223
				a := uint8(255)
				if transparent && x == 0 && y == 0 {
					a = 128
				}
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8((x*3 + int(seed>>24)) & 0xff),
					G: uint8((y*5 + int(seed>>16)) & 0xff),
					B: uint8(((x + y) + int(seed>>8)) & 0xff),
					A: a,
				})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	opaquePNG := makeNoisyPNG(false)
	if len(opaquePNG) <= visionPNGCompressThreshold {
		t.Fatalf("测试样本过小：%d", len(opaquePNG))
	}
	mime, compressed := prepareVisionImage("image/png", opaquePNG)
	if mime != "image/jpeg" || len(compressed) >= len(opaquePNG)/2 {
		t.Fatalf("大不透明 PNG 应转为显著更小的 JPEG：mime=%s len=%d->%d", mime, len(opaquePNG), len(compressed))
	}
	cfg, format, err := stdimage.DecodeConfig(bytes.NewReader(compressed))
	if err != nil || format != "jpeg" || cfg.Width != 640 || cfg.Height != 480 {
		t.Fatalf("压缩后的视觉图尺寸或格式异常：format=%s %dx%d err=%v", format, cfg.Width, cfg.Height, err)
	}

	// 3. 含真实透明像素的大 PNG 保持无损 PNG，不丢失透明通道。
	alphaPNG := makeNoisyPNG(true)
	if len(alphaPNG) <= visionPNGCompressThreshold {
		t.Fatalf("透明样本过小：%d", len(alphaPNG))
	}
	if aMime, aOut := prepareVisionImage("image/png", alphaPNG); aMime != "image/png" || !bytes.Equal(aOut, alphaPNG) {
		t.Fatalf("含透明像素的大 PNG 应保留原样：mime=%s len=%d->%d", aMime, len(alphaPNG), len(aOut))
	}
}
