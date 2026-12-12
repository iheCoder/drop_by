package dropby

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/model"
)

// 页面引用来自 Playwright 当前快照。成员自行决定查看、操作、切页和重新观察的时机。
func browserDefinition() ToolDefinition {
	return definition("browser", "操作本地浏览器。goto 打开网址，observe 查看结构，find 按文字查找，screenshot 查看画面或指定元素原图，点击、输入、按键、滚动等按当前快照里的 ref 定位。页面变化后用新引用。tabs 查看成员标签组和可操作页面（可接续用户移入组的网页），new 新建，close 关闭。标签页会跨工作保留。用完且无需接续的页面可以关闭，需要后续接续的可以保留。", map[string]any{
		"action":           map[string]any{"type": "string", "enum": []string{"tabs", "new", "close", "goto", "back", "forward", "reload", "observe", "find", "screenshot", "click", "fill", "press", "hover", "scroll", "wait"}},
		"tab":              textField("默认延续本项工作的操作页。弹窗不切页，跨工作或重连可从 tabs 选择标签页 ID 再 observe。无当前页时 goto 会新建页。changed_tabs 标明新页和来源变化，source 为 this_work 本工作创建、other_work 其他工作创建、popup 弹窗、unknown 来源未确认（含用户移入或重连的页）"),
		"description":      textField("可选，简述这一步想对什么对象做什么，供最近行动回看"),
		"url":              textField("goto 目标地址，new 时可选"),
		"ref":              textField("元素编号。observe 可指定局部，scroll 可指定滚动区域，press 省略则在页面按键"),
		"text":             textField("fill 填写的内容，find 查找的文字，wait 按网页正文匹配，和 ref 同用时只在指定区域内查找。图标按钮的无障碍名称可能没有对应正文，可直接等它的 ref"),
		"key":              textField("press 的按键或组合键"),
		"dx":               map[string]any{"type": "number", "description": "滚动的水平像素，默认 0"},
		"dy":               map[string]any{"type": "number", "description": "滚动的垂直像素，向下为正，默认一屏"},
		"snapshot":         map[string]any{"type": "boolean", "description": "操作后附上页面快照，默认开启，截图默认不附。observe 返回快照，find 返回匹配项"},
		"options":          textField("Playwright 原生选项的 JSON 字符串。screenshot 可传 fullPage、clip、scale、type 等，mask 用 ref 数组，文件由系统保存。wait 有文字或 ref 时可等 state=visible/hidden/attached/detached，否则等页面加载，timeout 是上限。无条件时也可单独用本工具的 time 指定等待毫秒数。控件消失可能只是重绘，流式内容可结合本轮区域的状态和正文判断。"),
		"snapshot_options": textField("可选 ariaSnapshot 原生选项 JSON 对象字符串，默认 mode=ai 带元素编号"),
	}, "action")
}

// 截图原件随整份工具结果持久化。工作窗口只存截图来源，断点续接和历史回读时仍取同一张图。
func (run ToolRun) contextResult() string {
	if run.Name != "browser" {
		return run.Result
	}
	return string(browserReceipt(run.ID, json.RawMessage(run.Result)))
}

func browserReceipt(id string, raw json.RawMessage) json.RawMessage {
	if !bytes.Contains(raw, []byte(`"screenshot"`)) {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	// 操作返回与工作取消可能同时发生。失败回执仍保留原始响应，图片引用也留在
	// browser 内，只有成员主动回读这条记录时才需要把原图交给模型。
	response := fields
	if partial := fields["browser"]; partial != nil {
		response = nil
		if json.Unmarshal(partial, &response) != nil {
			return raw
		}
	}
	if response["screenshot"] == nil {
		return raw
	}
	delete(response, "screenshot")
	response["browser_image_id"] = json.RawMessage(asJSON(id))
	if fields["browser"] != nil {
		fields["browser"] = json.RawMessage(asJSON(response))
	}
	return json.RawMessage(asJSON(fields))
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
		// 原始操作引用自身，read_tool_result 则引用已获准回读的那次 browser 操作。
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
				if run.Name == "browser" || run.Name == "read_tool_result" {
					add(run.receipt())
				}
			}
		}
	} else {
		for _, item := range readOrganizedReceipts(msg) {
			if item.Name == "browser" || item.Name == "read_tool_result" {
				read(item.Result)
			}
		}
	}
	return sources
}

// 只在组装供应商请求时按回执顺序恢复原图，避免把图片字节写回工作窗口。
func (s *Store) attachBrowserImages(history []ChatMessage) ([]ChatMessage, error) {
	copied := false
	for i, msg := range history {
		sources := browserImageSources(msg)
		if len(sources) == 0 {
			continue
		}
		if !copied {
			history = append([]ChatMessage(nil), history...)
			copied = true
		}
		images := make([]model.InputImage, 0, len(sources))
		for _, source := range sources {
			id := source.imageID
			// 搜索等外部工具也能返回同名字段。以数据库中的实际调用和回读目标为准，
			// 只有 browser 自己或已成功回读该图的 read_tool_result 才是图片来源。
			var raw string
			err := s.db.QueryRow(`SELECT CASE WHEN image.status='succeeded' THEN image.result ELSE json_extract(image.result,'$.browser') END
				FROM tool_runs receipt LEFT JOIN tool_runs image ON image.id=?1 AND image.name='browser'
				WHERE receipt.id=?2 AND ((receipt.name='browser' AND receipt.id=?1)
				OR (receipt.name='read_tool_result' AND receipt.status='succeeded' AND json_extract(receipt.result,'$.browser_image_id')=?1))`,
				id, source.receiptID).Scan(&raw)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("读取浏览器截图 %s: %w", id, err)
			}
			var payload struct {
				Screenshot struct {
					MIME string
					Data []byte
				}
			}
			if err = json.Unmarshal([]byte(raw), &payload); err != nil || len(payload.Screenshot.Data) == 0 {
				return nil, fmt.Errorf("浏览器记录 %s 缺少截图原件", id)
			}
			images = append(images, model.InputImage{Label: "浏览器截图 " + id, MIME: payload.Screenshot.MIME, Data: payload.Screenshot.Data})
		}
		history[i].Images = images
	}
	return history, nil
}
