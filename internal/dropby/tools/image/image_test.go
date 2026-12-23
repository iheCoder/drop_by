package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	stdimage "image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func makePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 12, G: 110, B: 96, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := stdimage.NewRGBA(stdimage.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeWebPVP8X(w, h int) []byte {
	buf := make([]byte, 30)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], 22)
	copy(buf[8:12], "WEBP")
	copy(buf[12:16], "VP8X")
	binary.LittleEndian.PutUint32(buf[16:20], 10)
	wm, hm := w-1, h-1
	buf[24], buf[25], buf[26] = byte(wm), byte(wm>>8), byte(wm>>16)
	buf[27], buf[28], buf[29] = byte(hm), byte(hm>>8), byte(hm>>16)
	return buf
}

func TestDecodeImage(t *testing.T) {
	mime, w, h, err := DecodeImage(makePNG(t, 32, 16))
	if err != nil || mime != "image/png" || w != 32 || h != 16 {
		t.Fatalf("PNG decode = (%q,%d,%d,%v)", mime, w, h, err)
	}
	mime, w, h, err = DecodeImage(makeJPEG(t, 48, 24))
	if err != nil || mime != "image/jpeg" || w != 48 || h != 24 {
		t.Fatalf("JPEG decode = (%q,%d,%d,%v)", mime, w, h, err)
	}
	mime, w, h, err = DecodeImage(makeWebPVP8X(1536, 1024))
	if err != nil || mime != "image/webp" || w != 1536 || h != 1024 {
		t.Fatalf("WebP decode = (%q,%d,%d,%v)", mime, w, h, err)
	}
	if _, _, _, err := DecodeImage([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)); err == nil {
		t.Fatalf("SVG must be rejected")
	}
}

func TestPrepareMergesDefaultsAndPreservesExplicitAndUnknownParams(t *testing.T) {
	models := map[string]ModelOption{
		"flare": {
			Alias: "flare", API: APIOpenAIImage, Provider: "OpenAI", Model: "gpt-image-2.6-flare",
			Options: map[string]any{"output_format": "png", "quality": "medium"},
		},
		"sunburst": {
			Alias: "sunburst", API: APIOpenAIImage, Provider: "OpenAI", Model: "gpt-image-2.6-sunburst",
			Options: map[string]any{"output_format": "png", "quality": "high"},
		},
	}

	// Default model + default options
	p, err := Prepare(`{"prompt":"雨夜旧书店票根"}`, models, "flare")
	if err != nil {
		t.Fatal(err)
	}
	if p.Option.Model != "gpt-image-2.6-flare" || p.Quality != "medium" || p.OutputFormat != "png" || p.N != 1 || !p.ContinueEdit {
		t.Fatalf("unexpected prepared defaults: %+v", p)
	}

	// Explicit overrides + custom 16-multiple size + unknown native passthrough
	p2, err := Prepare(`{"prompt":"改色调","model":"sunburst","images":["/api/generated-images/tool_1/0"],"continue_edit":false,"size":"1920x1088","quality":"xhigh","output_format":"webp","output_compression":85,"n":2,"custom_native_flag":"keep"}`, models, "flare")
	if err != nil {
		t.Fatal(err)
	}
	if p2.Option.Model != "gpt-image-2.6-sunburst" || p2.Quality != "xhigh" || p2.OutputFormat != "webp" || p2.Size != "1920x1088" || p2.N != 2 || p2.ContinueEdit {
		t.Fatalf("explicit overrides lost: %+v", p2)
	}
	if p2.Params["custom_native_flag"] != "keep" {
		t.Fatalf("unknown native param dropped: %+v", p2.Params)
	}
	if _, leaked := p2.Params["continue_edit"]; leaked {
		t.Fatalf("local option continue_edit leaked into upstream params")
	}

	// Transparent + jpeg must fail
	if _, err := Prepare(`{"prompt":"logo","background":"transparent","output_format":"jpeg"}`, models, "flare"); err == nil {
		t.Fatalf("expected transparent + jpeg error")
	}
	// Invalid size (not multiple of 16)
	if _, err := Prepare(`{"prompt":"x","size":"1000x1000"}`, models, "flare"); err == nil {
		t.Fatalf("expected invalid size error")
	}
	// Mask without images
	if _, err := Prepare(`{"prompt":"x","mask":"/api/chat-images/m1/0"}`, models, "flare"); err == nil {
		t.Fatalf("expected mask without images error")
	}
	// Protocol-breaking / internally-managed / unsupported params must be rejected
	for name, raw := range map[string]string{
		"stream_true":          `{"prompt":"x","stream":true}`,
		"partial_images":       `{"prompt":"x","partial_images":2}`,
		"encrypted_edit_state": `{"prompt":"x","encrypted_edit_state":"spoof"}`,
		"response_format_url":  `{"prompt":"x","response_format":"url"}`,
		"markup":               `{"prompt":"x","markup":"anno.png"}`,
	} {
		if _, err := Prepare(raw, models, "flare"); err == nil {
			t.Fatalf("%s expected error", name)
		}
	}
	if err := ValidateDefaultOptions(map[string]any{"markup": "anno.png"}); err == nil {
		t.Fatalf("ValidateDefaultOptions must reject markup")
	}
	// stream=false is accepted and stripped cleanly
	if p3, err := Prepare(`{"prompt":"x","stream":false}`, models, "flare"); err != nil {
		t.Fatalf("stream=false should be accepted: %v", err)
	} else if _, exists := p3.Params["stream"]; exists {
		t.Fatalf("stream=false should be stripped")
	}
}

func TestPricingReserveAndSettle(t *testing.T) {
	price, err := PriceForModel("gpt-image-2.6-sunburst")
	if err != nil {
		t.Fatal(err)
	}
	low := price.ReserveMicros("cat", 0, "1024x1024", "low", 1)
	high2 := price.ReserveMicros("cat", 2, "1536x1024", "high", 2)
	if !(low > 0 && high2 > low*4) {
		t.Fatalf("unexpected reservation scaling: low=%d high2=%d", low, high2)
	}

	u := Usage{InputTokens: 1120, OutputTokens: 9216, TotalTokens: 10336}
	u.InputDetails.TextTokens = 96
	u.InputDetails.ImageTokens = 1024
	u.InputDetails.CachedTextTokens = 16
	u.InputDetails.CachedImageTokens = 256
	// text: 80*5000 + 16*1250 = 420,000 nanos
	// img:  768*8000 + 256*2000 = 6,656,000 nanos
	// out:  9216*30000 = 276,480,000 nanos
	// total: 283,556,000 nanos => 283,556 micros
	cost, err := price.CostMicros(u, true)
	if err != nil || cost != 283_556 {
		t.Fatalf("cost = (%d, %v), want 283556", cost, err)
	}

	// Inconsistent usage must fail instead of silently undercharging
	bad := Usage{InputTokens: 100, OutputTokens: 500}
	bad.InputDetails.TextTokens = 90
	bad.InputDetails.ImageTokens = 50
	if _, err := price.CostMicros(bad, false); err == nil {
		t.Fatalf("expected inconsistent input_tokens_details error")
	}
}

func TestExecuteOpenAIGenerationsAndEditsMultipart(t *testing.T) {
	outPNG := makePNG(t, 64, 32)
	b64Out := base64.StdEncoding.EncodeToString(outPNG)

	var lastPath, lastCT string
	var lastJSON map[string]any
	var lastFormFields map[string]string
	var lastFiles []struct {
		field, name, ct string
		data            []byte
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastCT = r.Header.Get("Content-Type")
		if r.Header.Get("Authorization") != "Bearer secret-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(lastCT, "application/json") {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &lastJSON)
		} else {
			if err := r.ParseMultipartForm(10 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			lastFormFields = map[string]string{}
			for k, vs := range r.MultipartForm.Value {
				if len(vs) > 0 {
					lastFormFields[k] = vs[0]
				}
			}
			lastFiles = nil
			for field, headers := range r.MultipartForm.File {
				for _, h := range headers {
					f, _ := h.Open()
					data, _ := io.ReadAll(f)
					f.Close()
					lastFiles = append(lastFiles, struct {
						field, name, ct string
						data            []byte
					}{field, h.Filename, h.Header.Get("Content-Type"), data})
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"created":        1797872400,
			"background":     "opaque",
			"quality":        "high",
			"vendor_ext":     "preserved",
			"data": []map[string]any{{
				"b64_json":             b64Out,
				"revised_prompt":       "revised desc",
				"encrypted_edit_state": "enc-state-xyz",
				"item_ext":             42,
			}},
			"usage": map[string]any{
				"input_tokens":  120,
				"output_tokens": 2000,
				"total_tokens":  2120,
				"input_tokens_details": map[string]any{
					"text_tokens":  20,
					"image_tokens": 100,
				},
			},
		})
	}))
	defer srv.Close()

	models := map[string]ModelOption{
		"sunburst": {Alias: "sunburst", API: APIOpenAIImage, Provider: "OpenAI", Model: "gpt-image-2.6-sunburst"},
	}

	// 1. Generations JSON
	genReq, err := Prepare(`{"prompt":"画一只橘猫","size":"1536x1024","quality":"high","n":1}`, models, "sunburst")
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecuteOpenAI(context.Background(), srv.Client(), srv.URL, "secret-key", genReq, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if lastPath != "/images/generations" || lastJSON["model"] != "gpt-image-2.6-sunburst" || lastJSON["size"] != "1536x1024" {
		t.Fatalf("unexpected generation request: path=%s json=%+v", lastPath, lastJSON)
	}
	if res.Endpoint != "generations" || len(res.Images) != 1 || res.Images[0].Width != 64 || res.Images[0].EncryptedEditState != "enc-state-xyz" || !res.HasUsage || res.RawMeta["vendor_ext"] != "preserved" {
		t.Fatalf("unexpected generation response: %+v", res)
	}

	// 2. Multi-image Edit multipart + encrypted_edit_state
	ref1, ref2 := makePNG(t, 16, 16), makeJPEG(t, 20, 20)
	editReq, err := Prepare(`{"prompt":"换贝雷帽","images":["/api/generated-images/tool_1/0","/api/chat-images/m1/0"],"quality":"high"}`, models, "sunburst")
	if err != nil {
		t.Fatal(err)
	}
	res2, err := ExecuteOpenAI(context.Background(), srv.Client(), srv.URL, "secret-key", editReq, []ReferenceImage{
		{Source: "/api/generated-images/tool_1/0", Name: "prev.png", MIME: "image/png", Data: ref1},
		{Source: "/api/chat-images/m1/0", Name: "hat.jpg", MIME: "image/jpeg", Data: ref2},
	}, nil, "enc-state-xyz")
	if err != nil {
		t.Fatal(err)
	}
	if lastPath != "/images/edits" || !strings.HasPrefix(lastCT, "multipart/form-data") {
		t.Fatalf("unexpected edit request: path=%s ct=%s", lastPath, lastCT)
	}
	if lastFormFields["encrypted_edit_state"] != "enc-state-xyz" || !res2.UsedEditState {
		t.Fatalf("encrypted_edit_state not forwarded: fields=%+v used=%v", lastFormFields, res2.UsedEditState)
	}
	if len(lastFiles) != 2 || lastFiles[0].field != "image[]" || lastFiles[0].ct != "image/png" || lastFiles[1].ct != "image/jpeg" {
		t.Fatalf("unexpected multipart files: %+v", lastFiles)
	}
}

func TestExecuteOpenAIRejectsEmptyAndZeroUsageWithImages(t *testing.T) {
	outPNG := makePNG(t, 32, 32)
	b64Out := base64.StdEncoding.EncodeToString(outPNG)
	cases := []struct {
		name  string
		usage any
	}{
		{"empty_object", map[string]any{}},
		{"all_zero", map[string]any{"input_tokens": 0, "output_tokens": 0}},
		{"zero_output_with_images", map[string]any{"input_tokens": 100, "output_tokens": 0}},
		{"null_output_tokens", map[string]any{"input_tokens": 100, "output_tokens": nil}},
		{"null_input_tokens", map[string]any{"input_tokens": nil, "output_tokens": 500}},
	}
	models := map[string]ModelOption{
		"flare": {Alias: "flare", API: APIOpenAIImage, Provider: "OpenAI", Model: "gpt-image-2.6-flare"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"created": 1797872400,
					"data":    []map[string]any{{"b64_json": b64Out}},
					"usage":   tc.usage,
				})
			}))
			defer srv.Close()
			req, err := Prepare(`{"prompt":"cat"}`, models, "flare")
			if err != nil {
				t.Fatal(err)
			}
			res, err := ExecuteOpenAI(context.Background(), srv.Client(), srv.URL, "k", req, nil, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Images) != 1 || res.HasUsage {
				t.Fatalf("expected image with HasUsage=false, got imgs=%d hasUsage=%v", len(res.Images), res.HasUsage)
			}
		})
	}

	// 无图片返回的失败响应（如内容过滤）若报告 input_tokens>0、output_tokens=0，仍应视作可信用量正常结算。
	t.Run("error_without_images_keeps_zero_output_usage", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{"message": "safety rejected"},
				"usage": map[string]any{"input_tokens": 80, "output_tokens": 0},
			})
		}))
		defer srv.Close()
		req, err := Prepare(`{"prompt":"cat"}`, models, "flare")
		if err != nil {
			t.Fatal(err)
		}
		res, err := ExecuteOpenAI(context.Background(), srv.Client(), srv.URL, "k", req, nil, nil, "")
		if err == nil {
			t.Fatalf("expected HTTP 400 error")
		}
		if !res.HasUsage || res.Usage.InputTokens != 80 || res.Usage.OutputTokens != 0 {
			t.Fatalf("expected HasUsage=true with input=80 output=0, got has=%v usage=%+v", res.HasUsage, res.Usage)
		}
	})
}
