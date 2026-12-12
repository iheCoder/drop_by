package dropby

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"drop_by/internal/dropby/model"
)

// 页面引用来自 Playwright 当前快照。成员自行决定查看、操作、切页和重新观察的时机。
func browserDefinition() ToolDefinition {
	return definition("browser", "操作本地浏览器。goto 打开网址，observe 查看结构，find 按文字查找，screenshot 查看画面或指定元素原图，点击、输入、按键、滚动等按当前快照里的 ref 定位。页面变化后用新引用。tabs 查看成员标签组和可操作页面（可接续用户移入组的网页），new 新建，close 关闭，其他操作可直接指定标签页。", map[string]any{
		"action":           map[string]any{"type": "string", "enum": []string{"tabs", "new", "close", "goto", "back", "forward", "reload", "observe", "find", "screenshot", "click", "fill", "press", "hover", "scroll", "wait"}},
		"tab":              textField("默认延续本项工作的操作页。弹窗不切页，跨工作或重连可从 tabs 选择标签页 ID 再 observe。无当前页时 goto 会新建页"),
		"description":      textField("可选，简述这一步想对什么对象做什么，供最近行动回看"),
		"url":              textField("goto 目标地址，new 时可选"),
		"ref":              textField("元素编号。observe 可指定局部，scroll 可指定滚动区域，press 省略则在页面按键"),
		"text":             textField("fill 填写的内容，find 查找的文字，wait 可等待文字出现"),
		"key":              textField("press 的按键或组合键"),
		"dx":               map[string]any{"type": "number", "description": "滚动的水平像素，默认 0"},
		"dy":               map[string]any{"type": "number", "description": "滚动的垂直像素，向下为正，默认一屏"},
		"snapshot":         map[string]any{"type": "boolean", "description": "操作后附上页面快照，默认开启，截图默认不附。observe 返回快照，find 返回匹配项"},
		"options":          textField("可选 Playwright 当前操作的原生选项 JSON 对象字符串，screenshot 可传 fullPage、clip、scale、type 等，mask 用 ref 数组，文件由系统保存。wait 等待文字、ref 或页面加载。"),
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

// 只在供应商请求组装时恢复原图。回读工具也经由原有的来源权限检查，绝不把网页里的文字认成图片指令。
func (s *Store) attachBrowserImages(history []ChatMessage) ([]ChatMessage, error) {
	copied := false
	for i, msg := range history {
		if msg.Role != "tool" || !strings.Contains(msg.Content, `"browser_image_id"`) {
			continue
		}
		var receipt struct {
			RunID  string `json:"tool_run_id"`
			Result struct {
				ID     string `json:"browser_image_id"`
				Source string `json:"tool_run_id"`
				Name   string `json:"name"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(msg.Content), &receipt) != nil || receipt.Result.ID == "" {
			continue
		}
		id := receipt.Result.ID
		// 原始操作引用自身，read_tool_result 则引用已获准回读的那次 browser 操作。
		if id != receipt.RunID && !(receipt.Result.Name == "browser" && id == receipt.Result.Source) {
			continue
		}
		var raw string
		err := s.db.QueryRow(`SELECT CASE WHEN status='succeeded' THEN result ELSE json_extract(result,'$.browser') END
			FROM tool_runs WHERE id=? AND name='browser'`, id).Scan(&raw)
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
		if !copied {
			history = append([]ChatMessage(nil), history...)
			copied = true
		}
		history[i].Images = []model.InputImage{{Label: "浏览器截图 " + id, MIME: payload.Screenshot.MIME, Data: payload.Screenshot.Data}}
	}
	return history, nil
}
