package dropby

import (
	"context"
	"log/slog"
	"strings"

	"drop_by/internal/dropby/tools/discovery"
)

// 给正式行动一个轻量的发现入口。只用当前原话或工作的词法命中，
// 不为聊天另起模型请求或预读技能。主动检索仍能找回其他候选和可安装项。
func (e *Engine) skillSuggestions(ctx context.Context, w Work, messages []Message, seen int64) []string {
	n := 3
	if count := e.Config.Capabilities.Suggestions; count != nil {
		n = *count
	}
	if n <= 0 {
		return nil
	}
	var queries []string
	for _, msg := range messages {
		if msg.Seq <= seen {
			continue
		}
		if len(msg.RequestedSkills) > 0 {
			return nil
		}
		if msg.AuthorID == "user" && strings.TrimSpace(msg.Body) != "" {
			queries = append(queries, msg.Body)
		}
	}
	if len(queries) == 0 && w.Kind != "chat" && strings.TrimSpace(w.Instruction) != "" {
		queries = []string{w.Instruction}
	}
	if len(queries) == 0 {
		return nil
	}
	idx, err := e.Store.skillIndex()
	if err != nil {
		slog.Warn("未能读取技能建议", "work", w.ID, "error", err)
		return nil
	}
	var docs []discovery.Document
	for _, name := range idx.names() {
		if entry := idx.entries[name]; entry.available() {
			docs = append(docs, discovery.Document{ID: "skill:" + name, Name: name, Description: entry.Description, Aliases: entry.Aliases})
		}
	}
	order, err := discovery.Rank(ctx, docs, discovery.Query{Hints: queries}, nil)
	if err != nil {
		return nil
	}
	var names []string
	for _, i := range order[:min(len(order), n)] {
		names = append(names, docs[i].Name)
	}
	return names
}
