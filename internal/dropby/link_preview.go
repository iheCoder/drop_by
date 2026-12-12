package dropby

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// 只向界面交付来源页的公开元信息。不转发浏览器的认证信息，不执行网页，
// 也不把摘要写回聊天、作品或模型上下文。预览失败不影响原链接。
type linkPreview struct {
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Image       string `json:"image,omitempty"`
	Kind        string `json:"kind,omitempty"`
}

func previewURL(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}

// 检查每次实际连接的 IP，包含 DNS 解析、重定向以及 IPv4 映射地址。
// 本机 API 和局域网不能成为聊天里一条外链的后台读取目标。
func previewAddress(addr string) bool {
	endpoint, err := netip.ParseAddrPort(addr)
	if err != nil {
		return false
	}
	ip := endpoint.Addr().Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip) &&
		!netip.MustParsePrefix("0.0.0.0/8").Contains(ip) && !netip.MustParsePrefix("198.18.0.0/15").Contains(ip) &&
		(!ip.Is6() || netip.MustParsePrefix("2000::/3").Contains(ip))
}

var previewHTTP = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		DialContext: (&net.Dialer{Control: func(_, addr string, _ syscall.RawConn) error {
			if !previewAddress(addr) {
				return errors.New("仅预览公网链接")
			}
			return nil
		}}).DialContext,
		IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 1 << 20,
	},
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 || !previewURL(r.URL) {
			return http.ErrUseLastResponse
		}
		r.Header.Del("Referer")
		return nil
	},
}

func previewLink(w http.ResponseWriter, r *http.Request) {
	var input struct {
		URL string `json:"url"`
	}
	if !readBody(w, r, &input) {
		return
	}
	respond(w, http.StatusOK, fetchPreview(r.Context(), previewHTTP, input.URL))
}

func fetchPreview(ctx context.Context, client *http.Client, raw string) linkPreview {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil || !previewURL(req.URL) {
		return linkPreview{}
	}
	req.URL.Fragment = ""
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	res, err := client.Do(req)
	if err != nil {
		return linkPreview{}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return linkPreview{}
	}
	// 分享地址可能没有文件扩展名。识别到媒体即关闭响应，交给浏览器按需播放。
	ct := res.Header.Get("Content-Type")
	typ, _, _ := mime.ParseMediaType(ct)
	switch family, _, _ := strings.Cut(typ, "/"); family {
	case "image", "audio", "video":
		return linkPreview{Kind: family}
	}
	if typ != "text/html" && typ != "application/xhtml+xml" {
		return linkPreview{}
	}
	// 只需要页头，限制异常文档和无结束标签的读取量。
	decoded, err := charset.NewReader(io.LimitReader(res.Body, 1<<20), ct)
	if err != nil {
		return linkPreview{}
	}
	return parsePreview(decoded, res.Request.URL)
}

func parsePreview(r io.Reader, base *url.URL) linkPreview {
	z := html.NewTokenizer(r)
	fields := map[string]string{}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken && tt != html.EndTagToken {
			continue
		}
		t := z.Token()
		if t.Data == "body" || (tt == html.EndTagToken && t.Data == "head") {
			break
		}
		if tt == html.EndTagToken {
			continue
		}
		if t.Data == "title" && z.Next() == html.TextToken {
			fields["title"] = string(z.Text())
		}
		if t.Data != "meta" {
			continue
		}
		var key, value string
		for _, a := range t.Attr {
			switch a.Key {
			case "property", "name":
				key = strings.ToLower(strings.TrimSpace(a.Val))
			case "content":
				value = strings.TrimSpace(a.Val)
			}
		}
		if key != "" && fields[key] == "" {
			fields[key] = value
		}
	}
	first := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(fields[k]); v != "" {
				return v
			}
		}
		return ""
	}
	p := linkPreview{Title: first("og:title", "twitter:title", "title"), Description: first("og:description", "twitter:description", "description")}
	if src := first("og:image:secure_url", "og:image", "twitter:image", "twitter:image:src"); src != "" {
		if imageURL, err := base.Parse(src); err == nil && previewURL(imageURL) {
			p.Image = imageURL.String()
		}
	}
	return p
}
