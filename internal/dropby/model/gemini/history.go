package gemini

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"drop_by/internal/dropby/model"
)

type content struct {
	Role  string            `json:"role,omitempty"`
	Parts []json.RawMessage `json:"parts"`
}

func (m *Client) source() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(Protocol+"\x00"+m.Provider+"\x00"+m.BaseURL+"\x00"+m.Model)))
}

func textPart(text string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"text": text})
	return raw
}

func (m *Client) history(messages []model.ChatMessage) ([]any, []json.RawMessage, error) {
	source := m.source()
	var system []json.RawMessage
	turns := make([]any, 0, len(messages))
	// 用本地 ID 领取回执，按原生调用的顺序组装，包括多个同名、无 ID 的调用。
	type pendingResponse struct {
		call   model.ToolCall
		part   json.RawMessage
		images []model.InputImage
	}
	var batch []pendingResponse
	var calls map[string]*pendingResponse
	withImages := func(parts []json.RawMessage, images []model.InputImage) []json.RawMessage {
		for _, im := range images {
			part, _ := json.Marshal(map[string]any{"inlineData": map[string]any{"mimeType": im.MIME, "data": im.Data}})
			parts = append(parts, textPart(im.Label), part)
		}
		return parts
	}
	flushResults := func() {
		var parts []json.RawMessage
		for i := range batch {
			if batch[i].part != nil {
				parts = append(parts, batch[i].part)
				batch[i].part = nil
			}
		}
		// 同批函数回执先按原顺序配对，再追加各自带来源的图片。
		for i := range batch {
			parts = withImages(parts, batch[i].images)
			batch[i].images = nil
		}
		if len(parts) > 0 {
			turns = append(turns, content{Role: "user", Parts: parts})
		}
	}
	appendText := func(role, text string) {
		if text != "" {
			turns = append(turns, content{Role: role, Parts: []json.RawMessage{textPart(text)}})
		}
	}
	for _, msg := range messages {
		if msg.Role != "tool" {
			flushResults()
		}
		switch msg.Role {
		case "system", "developer":
			if msg.Content != "" {
				system = append(system, textPart(msg.Content))
			}
		case "assistant":
			batch = nil
			if msg.NativeSource == source && len(msg.ResponseItems) == 1 {
				// 原始 Content 作为完整的一轮回传，保留签名的位置和扩展字段。
				turns = append(turns, msg.ResponseItems[0])
				batch = make([]pendingResponse, len(msg.ToolCalls))
				calls = make(map[string]*pendingResponse, len(batch))
				for i, call := range msg.ToolCalls {
					batch[i].call = call
					calls[call.ID] = &batch[i]
				}
				continue
			}
			calls = nil // 别的接入点的调用转成事实，回执仍带相同的本地 ID。
			appendText("model", msg.Content)
			for _, call := range msg.ToolCalls {
				fact, _ := json.Marshal(call)
				appendText("model", "先前的工具调用："+string(fact))
			}
		case "tool":
			if pending, ok := calls[msg.ToolCallID]; ok {
				result, err := functionResponse(pending.call, msg.Content)
				if err != nil {
					return nil, nil, err
				}
				pending.part = result
				pending.images = msg.Images
				delete(calls, msg.ToolCallID)
				continue
			}
			flushResults()
			msg.Content = "先前的工具结果（" + msg.ToolCallID + "）：" + msg.Content
			fallthrough
		case "user":
			if len(msg.Images) == 0 {
				appendText("user", msg.Content)
			} else {
				turns = append(turns, content{Role: "user", Parts: withImages([]json.RawMessage{textPart(msg.Content)}, msg.Images)})
			}
			for _, text := range model.LegacyUserText(msg.ResponseItems) {
				appendText("user", text)
			}
		default:
			return nil, nil, fmt.Errorf("Gemini 不支持历史角色 %q", msg.Role)
		}
	}
	flushResults()

	return turns, system, nil
}

func functionResponse(call model.ToolCall, result string) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	var response any = json.RawMessage(result)
	if json.Unmarshal([]byte(result), &object) != nil || object == nil {
		// Gemini 要求响应是对象。旧回执可能是文本、数组或标量，完整
		// 放进 output 字段，既保留原值也让函数结果能和 ID 原生配对。
		if !json.Valid([]byte(result)) {
			response = result
		}
		response = map[string]any{"output": response}
	}
	receipt := map[string]any{"name": call.Function.Name, "response": response}
	if !call.LocalIDOnly {
		receipt["id"] = call.ID
	}
	return json.Marshal(map[string]any{"functionResponse": receipt})
}
