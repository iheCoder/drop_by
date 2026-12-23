package dropby

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

// 原生搜索和独立搜索都把结果放在 results。不维护频道白名单：
// 只要供应商在片段开头给出单段引用编号就建立映射，不能把正文中提到的其他编号
// 也绑定到此网址；未命中的标准 turn 编号仍渲染为“来源未匹配”，避免私有区字符外露。
var (
	citationMarker = regexp.MustCompile("cite(?:[A-Za-z0-9_.:-]+)+")
	turnCitationID = regexp.MustCompile(`^turn[0-9]+[A-Za-z][A-Za-z0-9_-]*[0-9]+$`)
)

// 编号不是全局 ID。同一工作中的不同成员也可能有各自的搜索历史。
// 只读取命中的工作和作者，保留原始响应及调用参数供回读。
const citationResults = `SELECT json_group_array(json_extract(result,'$.results'))
 FROM tool_runs WHERE name='web' AND status='succeeded' AND json_valid(result)
 AND json_extract(result,'$.provider')='openai' AND `

// 旧消息只在读取带标记的气泡时做关联，不重写历史。共用消息解码，
// 聊天分页、按 ID 回读和成员 read_conversation 得到同样的链接。
const historicalCitations = `CASE WHEN instr(m.body,'cite')>0 THEN (` + citationResults +
	`member_id=m.author_id AND work_id=(SELECT work_id FROM messages WHERE id=m.id)
 AND created_at<=m.created_at) ELSE '' END`

type citationLinks map[string]string

func linksFromResults(raw string) citationLinks {
	var groups [][]json.RawMessage
	if json.Unmarshal([]byte(raw), &groups) != nil {
		return nil
	}
	links := citationLinks{}
	for _, group := range groups {
		for _, item := range group {
			var result struct{ Snippet, URL string }
			if json.Unmarshal(item, &result) != nil {
				continue
			}
			marker := citationMarker.FindString(result.Snippet)
			if marker == "" || !strings.HasPrefix(result.Snippet, marker) || strings.Count(marker, "") != 1 {
				continue
			}
			id := strings.TrimSuffix(strings.TrimPrefix(marker, "cite"), "")
			link := ""
			if u, err := url.Parse(result.URL); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" {
				// 括号、空白等不能截断 Markdown 链接。标题来自外部网页，用域名作可见名称。
				dest := strings.NewReplacer("(", "%28", ")", "%29", " ", "%20", "<", "%3C", ">", "%3E", "\\", "%5C").Replace(u.String())
				label := strings.TrimPrefix(u.Hostname(), "www.")
				link = "[" + label + "](" + dest + ")"
			}
			if prior, ok := links[id]; ok && prior != link {
				link = ""
			}
			links[id] = link
		}
	}
	return links
}

func (links citationLinks) render(body string) string {
	return citationMarker.ReplaceAllStringFunc(body, func(marker string) string {
		ids := strings.Split(strings.TrimSuffix(strings.TrimPrefix(marker, "cite"), ""), "")
		recognized := false
		for _, id := range ids {
			if _, ok := links[id]; ok || turnCitationID.MatchString(id) {
				recognized = true
				break
			}
		}
		if !recognized {
			return marker
		}
		var parts []string
		for _, id := range ids {
			link := links[id]
			if link == "" {
				link = "来源未匹配"
			}
			parts = append(parts, link)
		}
		return "（" + strings.Join(parts, "、") + "）"
	})
}
