package browser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

// 运行记录保留完整观察。普通回执只带这次选择的内容和可回读的原件字段名。
// 失败可能包着已取得的观察，沿用同一规则而不改写操作状态和错误。
func Receipt(id string, raw json.RawMessage) json.RawMessage {
	body, _ := render(id, raw, false)
	return body
}

// 回读时只将截图字节交给视觉通道，不再把档案折回索引。
func Original(id string, raw json.RawMessage) (json.RawMessage, bool) {
	return render(id, raw, true)
}

func render(id string, raw json.RawMessage, original bool) (json.RawMessage, bool) {
	if !bytes.Contains(raw, []byte(`"screenshot"`)) && (original || !bytes.Contains(raw, []byte(`"archive"`))) {
		return raw, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, false
	}
	response := fields
	if partial := fields["browser"]; partial != nil {
		response = nil
		if json.Unmarshal(partial, &response) != nil {
			return raw, false
		}
	}
	image := response["screenshot"] != nil
	if !original && response["archive"] != nil {
		var archive map[string]json.RawMessage
		if json.Unmarshal(response["archive"], &archive) == nil {
			keys := make([]string, 0, len(archive))
			for key := range archive {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			response["archived_fields"], _ = json.Marshal(keys)
			delete(response, "archive")
		}
	} else if !image {
		return raw, false
	}
	if image {
		delete(response, "screenshot")
		response["browser_image_id"], _ = json.Marshal(id)
	}
	if fields["browser"] != nil {
		fields["browser"], _ = json.Marshal(response)
	}
	out, _ := json.Marshal(fields)
	return out, image
}

// 文本回执只传来源。组装实际模型输入时，由宿主核对记录归属后交给工具解出原图。
func Screenshot(id, raw string) (mime string, data []byte, err error) {
	var payload struct {
		Screenshot struct {
			MIME string
			Data []byte
		}
	}
	if err = json.Unmarshal([]byte(raw), &payload); err != nil || len(payload.Screenshot.Data) == 0 {
		return "", nil, fmt.Errorf("浏览器记录 %s 缺少截图原件", id)
	}
	return payload.Screenshot.MIME, payload.Screenshot.Data, nil
}
