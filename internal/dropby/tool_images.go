package dropby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools/browser"
	"drop_by/internal/dropby/tools/web"
)

// 截图原件随整份工具结果持久化。工作窗口只存截图来源，断点续接和历史回读时仍取同一张图。
func (run ToolRun) contextResult() string {
	if run.Name == "web" && strings.Contains(run.Result, `"provider":"openai"`) {
		return web.OpenAIReceipt(run.Result)
	}
	// 在线搜索的全部供应商原件可按记录号回读。各来源的候选、错误和翻页位置直接交付。
	if run.Name == "search_capabilities" && strings.Contains(run.Result, `"sources":`) {
		var fields map[string]json.RawMessage
		var pages []map[string]json.RawMessage
		if json.Unmarshal([]byte(run.Result), &fields) == nil && json.Unmarshal(fields["sources"], &pages) == nil {
			for _, page := range pages {
				delete(page, "headers")
				delete(page, "raw")
			}
			fields["sources"] = json.RawMessage(asJSON(pages))
			fields["originals"] = json.RawMessage(asJSON("各来源的原始响应、完整结果列表和响应头已保存。用 external_recall 按此 ID 读取，path 填 /result/sources。"))
			return asJSON(fields)
		}
	}
	if run.Name != "browser" {
		return run.Result
	}
	return string(browser.Receipt(run.ID, json.RawMessage(run.Result)))
}

type browserImageSource struct {
	receiptID string
	imageID   string
}

// 整理上下文会把同批调用合入一条回执，还可单独选留旧工具记录。只识别这些
// 结构中的原始截图与主动回读来源，网页正文、聊天原话和整理便笺都不触发附图。
func browserImageSources(msg ChatMessage) []browserImageSource {
	if !strings.Contains(msg.Content, "browser_image_id") {
		return nil
	}
	var sources []browserImageSource
	add := func(receipt toolReceipt) {
		var result struct {
			ID     string `json:"browser_image_id"`
			Source string `json:"tool_run_id"`
			Name   string `json:"name"`
		}
		if json.Unmarshal(receipt.Result, &result) != nil || result.ID == "" {
			return
		}
		// 原始操作引用自身，external_recall 则引用已获准回读的那次 browser 操作。
		if result.ID == receipt.ID || (result.Name == "browser" && result.ID == result.Source) {
			sources = append(sources, browserImageSource{receipt.ID, result.ID})
		}
	}
	read := func(content string) {
		var receipt toolReceipt
		if json.Unmarshal([]byte(content), &receipt) == nil {
			add(receipt)
		}
	}
	if msg.Role == "tool" {
		read(msg.Content)
	} else if body, ok := strings.CutPrefix(msg.Content, organizedContextPrefix); ok && msg.Role == "user" && len(msg.ResponseItems) == 0 {
		var org organizedContext
		if json.Unmarshal([]byte(body), &org) == nil {
			for _, run := range org.ToolRuns {
				if run.Name == "browser" || run.Name == "external_recall" {
					add(run.receipt())
				}
			}
		}
	} else {
		for _, item := range readOrganizedReceipts(msg) {
			if item.Name == "browser" || item.Name == "external_recall" {
				read(item.Result)
			}
		}
	}
	return sources
}

type generatedImageSource struct {
	receiptID string
	runID     string
}

func generatedImageSources(msg ChatMessage) []generatedImageSource {
	if !strings.Contains(msg.Content, "generated_image_run_id") {
		return nil
	}
	var sources []generatedImageSource
	add := func(receipt toolReceipt) {
		if receipt.Status != "succeeded" || receipt.ID == "" {
			return
		}
		var result struct {
			RunID  string `json:"generated_image_run_id"`
			Source string `json:"tool_run_id"`
			Name   string `json:"name"`
		}
		if json.Unmarshal(receipt.Result, &result) != nil || result.RunID == "" {
			return
		}
		if result.RunID == receipt.ID || (result.Name == "generate_image" && result.RunID == result.Source) {
			sources = append(sources, generatedImageSource{receiptID: receipt.ID, runID: result.RunID})
		}
	}
	read := func(content string) {
		var receipt toolReceipt
		if json.Unmarshal([]byte(content), &receipt) == nil {
			add(receipt)
		}
	}
	if msg.Role == "tool" {
		read(msg.Content)
	} else if body, ok := strings.CutPrefix(msg.Content, organizedContextPrefix); ok && msg.Role == "user" && len(msg.ResponseItems) == 0 {
		var org organizedContext
		if json.Unmarshal([]byte(body), &org) == nil {
			for _, run := range org.ToolRuns {
				if run.Name == "generate_image" || run.Name == "external_recall" {
					add(run.receipt())
				}
			}
		}
	} else {
		for _, item := range readOrganizedReceipts(msg) {
			if item.Name == "generate_image" || item.Name == "external_recall" {
				read(item.Result)
			}
		}
	}
	return sources
}

// 仅在当轮已由无工具调用的 assistant 结束、且后续又到达新消息块之后，退回为纯文本地址，
// 避免同次工作内多步工具循环过早失明，也避免早期生成图在后续无关轮次重复占满视觉输入。
func retiredGeneratedReceipt(history []ChatMessage, idx int) bool {
	seenCompleted := false
	for j := idx + 1; j < len(history); j++ {
		if history[j].Role == "assistant" && len(history[j].ToolCalls) == 0 {
			seenCompleted = true
			continue
		}
		if seenCompleted {
			if _, msgs, ok := messageBlock(history[j]); ok && len(msgs) > 0 {
				return true
			}
		}
	}
	return false
}

// 只在组装供应商请求时按回执顺序恢复原图，避免把图片字节写回工作窗口。
func (s *Store) attachBrowserImages(history []ChatMessage) ([]ChatMessage, error) {
	copied := false
	for i, msg := range history {
		sources := browserImageSources(msg)
		genSources := generatedImageSources(msg)
		if len(genSources) > 0 && retiredGeneratedReceipt(history, i) {
			genSources = nil
		}
		if len(sources) == 0 && len(genSources) == 0 {
			continue
		}
		if !copied {
			history = append([]ChatMessage(nil), history...)
			copied = true
		}
		images := make([]model.InputImage, 0, len(sources)+len(genSources))
		for _, source := range sources {
			id := source.imageID
			// 搜索等外部工具也能返回同名字段。以数据库中的实际调用和回读目标为准，
			// 只有 browser 自己或已成功回读该图的 external_recall 才是图片来源。
			var raw string
			err := s.db.QueryRow(`SELECT CASE WHEN image.status='succeeded' THEN image.result ELSE json_extract(image.result,'$.browser') END
				FROM tool_runs receipt LEFT JOIN tool_runs image ON image.id=?1 AND image.name='browser'
				WHERE receipt.id=?2 AND ((receipt.name='browser' AND receipt.id=?1)
				OR (receipt.name='external_recall' AND receipt.status='succeeded' AND json_extract(receipt.result,'$.browser_image_id')=?1))`,
				id, source.receiptID).Scan(&raw)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("读取浏览器截图 %s: %w", id, err)
			}
			mime, data, err := browser.Screenshot(id, raw)
			if err != nil {
				return nil, err
			}
			images = append(images, model.InputImage{Label: "浏览器截图 " + id, MIME: mime, Data: data})
		}
		for _, source := range genSources {
			var viewer string
			err := s.db.QueryRow(`SELECT receipt.member_id
				FROM tool_runs receipt
				JOIN tool_runs image ON image.id=?1 AND image.name='generate_image' AND image.status='succeeded'
				WHERE receipt.id=?2 AND ((receipt.name='generate_image' AND receipt.id=?1)
				OR (receipt.name='external_recall' AND receipt.status='succeeded' AND json_extract(receipt.result,'$.generated_image_run_id')=?1))`,
				source.runID, source.receiptID).Scan(&viewer)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("核对生成图片记录 %s: %w", source.runID, err)
			}
			genImgs, err := s.loadGeneratedImagesForRun(context.Background(), source.runID, viewer)
			if err != nil {
				return nil, fmt.Errorf("读取生成图片 %s: %w", source.runID, err)
			}
			for _, im := range genImgs {
				label := fmt.Sprintf("生成图片 %d：%s（%d×%d）", im.Position+1, generatedImageURL(im.RunID, im.Position), im.Width, im.Height)
				images = append(images, model.InputImage{Label: label, MIME: im.MIME, Data: im.Data})
			}
		}
		if len(images) > 0 {
			history[i].Images = append(append([]model.InputImage(nil), history[i].Images...), images...)
		}
	}
	return history, nil
}
