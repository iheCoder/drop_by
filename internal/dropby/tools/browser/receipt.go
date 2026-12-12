package browser

import (
	"bytes"
	"encoding/json"
	"fmt"
)

func Receipt(id string, raw json.RawMessage) json.RawMessage {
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
	response["browser_image_id"], _ = json.Marshal(id)
	if fields["browser"] != nil {
		fields["browser"], _ = json.Marshal(response)
	}
	out, _ := json.Marshal(fields)
	return out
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
