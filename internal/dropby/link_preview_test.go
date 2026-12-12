package dropby

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 用不带公网拨号器的测试客户端走完整 HTTP 读取。相对图片以最终 URL 为准，
// 浏览器的登录信息和片段都不属于来源站请求。正文里的同名标签不能覆盖页头。
func TestLinkPreviewMetadataAndMedia(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/share", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/entry/page?lang=zh", 302)
	})
	mux.HandleFunc("/entry/page", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "lang=zh" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Referer() != "" {
			t.Errorf("unexpected preview request: %v %v", r.URL, r.Header)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<head><title>默认</title><meta content="月 &amp; 星" property="og:title"><meta name="description" content="一小段介绍"><meta property="og:image" content="../images/a.png?v=1&amp;b=2"></head><body><meta property="og:description" content="正文"></body>`)
	})
	mux.HandleFunc("/track", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write([]byte("sample"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := srv.Client()
	client.CheckRedirect = previewHTTP.CheckRedirect
	for path, want := range map[string]linkPreview{
		"/share#position": {Title: "月 & 星", Description: "一小段介绍", Image: srv.URL + "/images/a.png?v=1&b=2"},
		"/track":          {Kind: "audio"}, "/missing": {},
	} {
		if got := fetchPreview(context.Background(), client, srv.URL+path); got != want {
			t.Errorf("%s: %+v, want %+v", path, got, want)
		}
	}
}

// 正式服务不能把本机接口当作公开网页。逐个连接检查，重定向也不复用最初的地址判断。
func TestLinkPreviewPublicDestinations(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8090", "[::1]:443", "[::ffff:127.0.0.1]:80", "10.0.0.1:80", "169.254.169.254:80", "192.168.1.3:80", "[fd00::2]:8080"} {
		if previewAddress(addr) {
			t.Errorf("unexpected public address %s", addr)
		}
	}
	if !previewAddress("1.1.1.1:443") || !previewAddress("[2606:4700:4700::1111]:443") {
		t.Fatal("公网连接误判")
	}
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("不应读取本机服务") }))
	defer local.Close()
	for _, u := range []string{local.URL, "file:///tmp/page", "https://user:pass@example.com/"} {
		req := httptest.NewRequest("POST", "http://localhost/api/link-preview", strings.NewReader(fmt.Sprintf(`{"url":%q}`, u)))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		NewHandler(nil).ServeHTTP(rr, req)
		if rr.Code != 200 || strings.TrimSpace(rr.Body.String()) != "{}" {
			t.Fatalf("无法预览时应保留链接 %d: %s", rr.Code, rr.Body.String())
		}
	}
}
