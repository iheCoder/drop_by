package observe

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

const oldImageMarker = "[图片附件，原图见聊天消息]"

// 图前的标签由聊天服务从原消息生成，两种供应商都按“标签、图片”成对发送。
// 只处理这些附件。供应商的未知字段、外部图片 URL 和用户文本照原样保留。
func chatImageReference(label string) (message string, position int, ok bool) {
	label, ok = strings.CutPrefix(label, "消息 ")
	message, rest, found := strings.Cut(label, " 的图片 ")
	number, _, sep := strings.Cut(rest, "：")
	n, err := strconv.Atoi(number)
	return message, n - 1, ok && found && sep && message != "" && n > 0 && err == nil
}

type imageVerifier func(message string, position int, encoded string) error

func ModelTraceInput(raw []byte) string {
	output, _ := referenceSnapshotImages(raw, nil)
	return string(output)
}

// 历史迁移先让调用方核对原图字节，再用同一引用格式替换。原有计数请求
// 在 Gemini 中多包了一层 generateContentRequest，发给供应商的正文始终独立。
func referenceSnapshotImages(raw []byte, verify imageVerifier) ([]byte, error) {
	if !bytes.Contains(raw, []byte(`"input_image"`)) && !bytes.Contains(raw, []byte(`"inlineData"`)) {
		return raw, nil
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return raw, nil
	}
	if nested := body["generateContentRequest"]; nested != nil {
		updated, err := referenceSnapshotImages(nested, verify)
		if err != nil || bytes.Equal(updated, nested) {
			return raw, err
		}
		body["generateContentRequest"] = updated
		return json.Marshal(body)
	}
	modified := false
	for key, field := range map[string]string{"input": "content", "contents": "parts"} {
		var items []map[string]json.RawMessage
		if json.Unmarshal(body[key], &items) != nil {
			continue
		}
		changed := false
		for _, item := range items {
			field := field
			if key == "input" && string(item["type"]) == `"function_call_output"` {
				field = "output"
			}
			var parts []map[string]json.RawMessage
			if json.Unmarshal(item[field], &parts) != nil {
				continue
			}
			itemChanged := false
			for i := 1; i < len(parts); i++ {
				part := parts[i]
				var label string
				if json.Unmarshal(parts[i-1]["text"], &label) != nil {
					continue
				}
				message, pos, ok := chatImageReference(label)
				browserID, browser := strings.CutPrefix(label, "浏览器截图 ")
				if !ok && !browser {
					continue
				}
				var value, encoded string
				dest, prop := part, "image_url"
				var inline map[string]json.RawMessage
				switch {
				case string(part["type"]) == `"input_image"`:
					if json.Unmarshal(part[prop], &value) != nil {
						continue
					}
					if value != oldImageMarker {
						header, data, found := strings.Cut(value, ",")
						if !found || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
							continue
						}
						encoded = data
					}
				case part["inlineData"] != nil:
					if json.Unmarshal(part["inlineData"], &inline) != nil || json.Unmarshal(inline["data"], &value) != nil || value == "" || strings.HasPrefix(value, "/api/chat-images/") {
						continue
					}
					dest, prop = inline, "data"
					if value != oldImageMarker {
						encoded = value
					}
				default:
					continue
				}
				if browser {
					dest[prop], _ = json.Marshal("[浏览器截图，原件见工具记录 " + browserID + "]")
				} else {
					if verify != nil {
						if err := verify(message, pos, encoded); err != nil {
							return nil, err
						}
					}
					dest[prop], _ = json.Marshal("/api/chat-images/" + url.PathEscape(message) + "/" + strconv.Itoa(pos))
				}
				if inline != nil {
					part["inlineData"], _ = json.Marshal(inline)
				}
				itemChanged = true
			}
			if itemChanged {
				item[field], _ = json.Marshal(parts)
				changed = true
			}
		}
		if changed {
			body[key], _ = json.Marshal(items)
			modified = true
		}
	}
	if !modified {
		return raw, nil
	}
	return json.Marshal(body)
}
