package image

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	stdimage "image"
	_ "image/jpeg"
	_ "image/png"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"drop_by/internal/dropby/upstream"
)

// ReferenceImage 为读取自本地数据库或浏览器截图的参考图原件。
type ReferenceImage struct {
	Source string
	Name   string
	MIME   string
	Data   []byte
}

// GeneratedImage 为上游返回并经本地格式校验后的单张图片。
type GeneratedImage struct {
	Position           int
	MIME               string
	Width              int
	Height             int
	Data               []byte
	RevisedPrompt      string
	EncryptedEditState string
	Extra              map[string]any
}

// Response 汇总 OpenAI Images API 的解码结果、用量与脱去巨型字节后的原始元信息。
type Response struct {
	Endpoint      string
	UsedEditState bool
	Images        []GeneratedImage
	HasUsage      bool
	Usage         Usage
	RawMeta       map[string]any
	RawResponse   string
}

// DecodeImage 核验字节头并解码 PNG、JPEG 或 WebP 的真实 MIME 与尺寸，拒绝 SVG/HTML 等非位图内容。
func DecodeImage(raw []byte) (string, int, int, error) {
	if len(raw) == 0 {
		return "", 0, 0, fmt.Errorf("图片数据为空")
	}
	if w, h, ok := decodeWebPSize(raw); ok {
		return "image/webp", w, h, nil
	}
	cfg, format, err := stdimage.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", 0, 0, fmt.Errorf("无法识别为有效的 PNG、JPEG 或 WebP 图片")
	}
	switch format {
	case "png":
		return "image/png", cfg.Width, cfg.Height, nil
	case "jpeg":
		return "image/jpeg", cfg.Width, cfg.Height, nil
	default:
		return "", 0, 0, fmt.Errorf("不支持的图片格式 %q，仅支持 PNG、JPEG、WebP", format)
	}
}

// decodeWebPSize 解析 RIFF/WEBP 的 VP8、VP8L 和 VP8X 帧头尺寸，避免引入额外第三方依赖。
func decodeWebPSize(raw []byte) (int, int, bool) {
	if len(raw) < 30 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		return 0, 0, false
	}
	chunk := string(raw[12:16])
	switch chunk {
	case "VP8X":
		w := int(raw[24]) | int(raw[25])<<8 | int(raw[26])<<16
		h := int(raw[27]) | int(raw[28])<<8 | int(raw[29])<<16
		return w + 1, h + 1, w >= 0 && h >= 0
	case "VP8L":
		if raw[20] != 0x2f {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(raw[21:25])
		w := int(bits&0x3fff) + 1
		h := int((bits>>14)&0x3fff) + 1
		return w, h, w > 0 && h > 0
	case "VP8 ":
		if raw[23] != 0x9d || raw[24] != 0x01 || raw[25] != 0x2a {
			return 0, 0, false
		}
		w := int(binary.LittleEndian.Uint16(raw[26:28]) & 0x3fff)
		h := int(binary.LittleEndian.Uint16(raw[28:30]) & 0x3fff)
		return w, h, w > 0 && h > 0
	default:
		return 0, 0, false
	}
}

// ExecuteOpenAI 根据是否携带参考图选择 /images/generations（JSON）或 /images/edits（multipart/form-data）。
func ExecuteOpenAI(ctx context.Context, client *http.Client, baseURL, apiKey string, req Prepared, refs []ReferenceImage, mask *ReferenceImage, editState string) (Response, error) {
	base := strings.TrimRight(baseURL, "/")
	var raw string
	var envelope map[string]json.RawMessage
	var endpoint string
	var usedEditState bool
	var err error

	if len(refs) == 0 {
		endpoint = "generations"
		payload, marshalErr := json.Marshal(req.Params)
		if marshalErr != nil {
			return Response{}, marshalErr
		}
		err = upstream.PostJSON(ctx, client, base+"/images/generations", apiKey, payload, &envelope, &raw)
	} else {
		endpoint = "edits"
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for k, v := range req.Params {
			if err = writeFormField(writer, k, v); err != nil {
				return Response{}, err
			}
		}
		if editState != "" && req.ContinueEdit {
			if err = writer.WriteField("encrypted_edit_state", editState); err != nil {
				return Response{}, err
			}
			usedEditState = true
		}
		fieldName := "image"
		if len(refs) > 1 {
			fieldName = "image[]"
		}
		for i, ref := range refs {
			name := ref.Name
			if name == "" {
				name = fmt.Sprintf("ref_%d%s", i, extForMIME(ref.MIME))
			}
			if err = writeFormImage(writer, fieldName, name, ref.MIME, ref.Data); err != nil {
				return Response{}, err
			}
		}
		if mask != nil {
			name := mask.Name
			if name == "" {
				name = "mask.png"
			}
			if err = writeFormImage(writer, "mask", name, mask.MIME, mask.Data); err != nil {
				return Response{}, err
			}
		}
		if err = writer.Close(); err != nil {
			return Response{}, err
		}
		err = upstream.PostMultipart(ctx, client, base+"/images/edits", apiKey, writer.FormDataContentType(), body.Bytes(), &envelope, &raw)
	}

	resp := Response{
		Endpoint:      endpoint,
		UsedEditState: usedEditState,
		RawResponse:   raw,
	}
	if len(envelope) > 0 {
		if rawUsage, ok := envelope["usage"]; ok && len(rawUsage) > 0 && string(bytes.TrimSpace(rawUsage)) != "null" {
			var probe struct {
				InputTokens  *int `json:"input_tokens"`
				OutputTokens *int `json:"output_tokens"`
			}
			var u Usage
			// 拒绝空对象 {}、缺少字段或字段为 null/负数的伪 usage，避免把已生成的收费请求误结为零元或残缺费用。
			if json.Unmarshal(rawUsage, &probe) == nil && probe.InputTokens != nil && probe.OutputTokens != nil &&
				*probe.InputTokens >= 0 && *probe.OutputTokens >= 0 && json.Unmarshal(rawUsage, &u) == nil {
				resp.Usage = u
				resp.HasUsage = true
			}
		}
	}
	if err != nil {
		return resp, upstream.WithExecutionEvidence(err, len(envelope["data"]) > 0)
	}

	// 解析所有图片条目并保留未知扩展字段，剥离巨型 base64 和密文避免污染工具回执。
	var items []map[string]json.RawMessage
	if err = json.Unmarshal(envelope["data"], &items); err != nil || len(items) == 0 {
		return resp, fmt.Errorf("生图接口没有返回有效的图片数据")
	}
	resp.Images = make([]GeneratedImage, 0, len(items))
	for i, item := range items {
		var b64, revised, state string
		_ = json.Unmarshal(item["b64_json"], &b64)
		_ = json.Unmarshal(item["revised_prompt"], &revised)
		_ = json.Unmarshal(item["encrypted_edit_state"], &state)
		if b64 == "" {
			return resp, fmt.Errorf("第 %d 张图片缺少 b64_json 数据", i+1)
		}
		rawBytes, decErr := base64.StdEncoding.DecodeString(b64)
		if decErr != nil {
			return resp, fmt.Errorf("第 %d 张图片 Base64 解码失败：%w", i+1, decErr)
		}
		mimeType, w, h, imgErr := DecodeImage(rawBytes)
		if imgErr != nil {
			return resp, fmt.Errorf("第 %d 张图片校验失败：%w", i+1, imgErr)
		}
		extra := map[string]any{}
		for k, v := range item {
			switch k {
			case "b64_json", "revised_prompt", "encrypted_edit_state":
				continue
			default:
				var decoded any
				if json.Unmarshal(v, &decoded) == nil {
					extra[k] = decoded
				}
			}
		}
		resp.Images = append(resp.Images, GeneratedImage{
			Position:           i,
			MIME:               mimeType,
			Width:              w,
			Height:             h,
			Data:               rawBytes,
			RevisedPrompt:      revised,
			EncryptedEditState: state,
			Extra:              extra,
		})
	}
	// 成功交付图片却报告输出 token 非正数（如 output_tokens=0），不是可信的收费依据，按缺少用量保留保守预留。
	if resp.HasUsage && len(resp.Images) > 0 && resp.Usage.OutputTokens <= 0 {
		resp.HasUsage = false
	}

	rawMeta := map[string]any{}
	for k, v := range envelope {
		if k == "data" || k == "usage" {
			continue
		}
		var decoded any
		if json.Unmarshal(v, &decoded) == nil {
			rawMeta[k] = decoded
		}
	}
	if len(rawMeta) > 0 {
		resp.RawMeta = maps.Clone(rawMeta)
	}
	return resp, nil
}

func writeFormField(w *multipart.Writer, key string, value any) error {
	switch v := value.(type) {
	case string:
		return w.WriteField(key, v)
	case int:
		return w.WriteField(key, strconv.Itoa(v))
	case int64:
		return w.WriteField(key, strconv.FormatInt(v, 10))
	case float64:
		return w.WriteField(key, strconv.FormatFloat(v, 'f', -1, 64))
	case json.Number:
		return w.WriteField(key, v.String())
	case bool:
		return w.WriteField(key, strconv.FormatBool(v))
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return w.WriteField(key, string(encoded))
	}
}

// OpenAI /v1/images/edits 要求每个文件段携带真实图片 MIME，不能用默认的 application/octet-stream。
func writeFormImage(w *multipart.Writer, field, filename, mimeType string, data []byte) error {
	h := make(textproto.MIMEHeader)
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, esc.Replace(field), esc.Replace(filename)))
	h.Set("Content-Type", mimeType)
	part, err := w.CreatePart(h)
	if err != nil {
		return err
	}
	_, err = part.Write(data)
	return err
}

func extForMIME(m string) string {
	switch m {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	default:
		return ".png"
	}
}
