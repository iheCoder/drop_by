package dropby

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"golang.org/x/net/html"
)

// 按界面上可以回到的原位置组织文本。投票、接龙等共享“产物”筛选，
// 各自的选项编号、参与者等只用于打开结果后的精确定位。
type searchField struct{ name, key, text string }
type searchDocument struct {
	hit    searchHit
	fields []searchField
}

func (d *searchDocument) add(field, key, text string) {
	if strings.TrimSpace(text) != "" {
		d.fields = append(d.fields, searchField{field, key, text})
	}
}

// Markdown 和网页最终都只提取文字，不把标签、样式和脚本当作可搜索正文。
// 保留内嵌 HTML 供下方解析，与阅读器一样去掉隐藏节点。中间 HTML 不发送给浏览器。
var searchMarkdown = goldmark.New(goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(gmhtml.WithUnsafe()))

func (d *searchDocument) prose(field, source string, web bool) {
	if source == "" {
		return
	}
	if !web && !strings.ContainsAny(source, "<>&[]*_~#`|\\") {
		d.add(field, "", source)
		return
	}
	if !web {
		var rendered bytes.Buffer
		if err := searchMarkdown.Convert([]byte(source), &rendered); err != nil {
			d.add(field, "", source)
			return
		}
		source = rendered.String()
	}
	root, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return
	}
	var text strings.Builder
	var links []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			text.WriteString(n.Data)
			return
		}
		if n.Type == html.ElementNode {
			if slices.ContainsFunc(n.Attr, func(attr html.Attribute) bool { return attr.Key == "hidden" }) {
				return
			}
			switch n.Data {
			case "script", "style", "head", "title", "noscript", "template", "iframe", "svg":
				return
			case "button", "form", "nav":
				if web {
					return
				}
			case "p", "br", "li", "div", "section", "article", "h1", "h2", "h3", "h4", "h5", "h6", "tr", "td", "th":
				text.WriteByte('\n')
			}
			for _, attr := range n.Attr {
				if n.Data == "a" && attr.Key == "href" && (strings.HasPrefix(attr.Val, "https://") || strings.HasPrefix(attr.Val, "http://")) {
					links = append(links, attr.Val)
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	d.add(field, "", strings.TrimSpace(text.String()))
	for _, url := range links {
		d.add("url", url, url)
	}
}

func messageSearchDocument(m Message) searchDocument {
	d := searchDocument{hit: searchHit{Type: "message", ID: m.ID, Room: m.ConversationID, Author: m.AuthorID, At: m.CreatedAt}}
	if card := m.Card; card != nil {
		d.hit.Type, d.hit.Kind = "product", card.Kind
		d.prose("title", m.Body, false)
		if len(d.fields) > 0 {
			d.hit.Title = d.fields[0].text
		}
		for i, option := range card.Options {
			d.add("option", strconv.Itoa(i), option)
		}
		for _, entry := range card.Entries {
			d.add("entry", entry.ActorID, entry.Text)
		}
		d.prose("reveal", card.Reveal, false)
	} else {
		d.prose("body", m.Body, false)
	}
	if q := m.ArtifactQuote; q != nil {
		d.add("quote", "", q.Title)
		d.add("quote", "", q.Text)
	}
	if m.Question != nil && m.Body != m.Question.Text {
		d.add("question", "", m.Question.Text)
	}
	// 选择题关闭后，聊天只保留问题原文。
	if m.Question != nil && m.QuestionStatus == "open" {
		for i, option := range m.Question.Options {
			d.add("choice", strconv.Itoa(i), option)
		}
	}
	for _, file := range m.Images {
		d.add("attachment", file.Name, file.Name)
	}
	for _, file := range m.Media {
		d.add("attachment", file.Name, file.Name)
	}
	return d
}

// 只读取元数据，不读取二进制附件，也不把每条消息背后的工具调用当成聊天内容。
// 先释放唯一的 SQLite 连接，再进行分词和匹配，避免输入期间阻塞正常发送。
func (s *Store) searchMessages(ctx context.Context, filter string) ([]Message, error) {
	query := `SELECT ` + chatMessageColumns + ` FROM messages m LEFT JOIN message_questions q ON q.message_id=m.id
        WHERE NOT (m.author_id='system' AND substr(m.id,1,7)='budget_')`
	if filter == "message" {
		query += " AND NOT EXISTS(SELECT 1 FROM message_cards WHERE message_id=m.id)"
	}
	if filter == "product" {
		query += " AND EXISTS(SELECT 1 FROM message_cards WHERE message_id=m.id)"
	}
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var messages []Message
	for rows.Next() {
		m, err := scanChatMessage(rows)
		if err != nil {
			return nil, fmt.Errorf("读取搜索消息 %s: %w", m.ID, err)
		}
		messages = append(messages, m)
	}
	restoreVotedCards(messages, "user")
	return messages, rows.Err()
}

// 跨会话合并成果架的可见版本。聊天内保存的直接归回原聊天；个人作品
// 只能通过作者在某个聊天中实际分享的那一版进入结果，同版多次分享只取一处。
func (s *Store) searchArtifacts(ctx context.Context) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `WITH shared AS (
        SELECT message.author_id, message.conversation_id,
          json_extract(CASE WHEN json_valid(run.result) THEN run.result ELSE '{}' END,'$.artifact_id') AS id,
          json_extract(CASE WHEN json_valid(run.result) THEN run.result ELSE '{}' END,'$.version') AS version,
          message.seq
        FROM messages message JOIN json_each(message.evidence) evidence
        JOIN tool_runs run ON run.id=evidence.value AND run.name='save_artifact' AND run.status='succeeded'
    ), latest AS (
        SELECT author_id,id,version,conversation_id,max(seq) FROM shared GROUP BY author_id,id,version
    )
    SELECT a.id,coalesce(a.conversation_id,l.conversation_id),a.member_id,a.title,a.content,a.version,a.created_at,a.format
    FROM artifacts a LEFT JOIN latest l ON a.conversation_id IS NULL AND l.author_id=a.member_id
        AND l.id=a.id AND l.version=a.version
    WHERE a.conversation_id IS NOT NULL OR l.conversation_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var works []Artifact
	for rows.Next() {
		var a Artifact
		if err := rows.Scan(&a.ID, &a.ConversationID, &a.MemberID, &a.Title, &a.Content, &a.Version, &a.CreatedAt, &a.Format); err != nil {
			return nil, err
		}
		works = append(works, a)
	}
	return works, rows.Err()
}
