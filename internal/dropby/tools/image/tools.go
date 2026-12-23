package image

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"drop_by/internal/dropby/model"
	"drop_by/internal/dropby/tools"
)

const (
	ToolName       = "generate_image"
	APIOpenAIImage = "openai_images"
	MaxRefImages   = 16
)

// ModelOption 对应 config.yaml 中 image.models 的一个可用生图档位。
type ModelOption struct {
	Alias       string
	Description string
	API         string
	Provider    string
	Model       string
	Options     map[string]any
}

// Definition 按当前生效配置生成工具声明。未配置任何模型时仍保留完整结构供个人中心展示。
func Definition(models []ModelOption, defaultAlias string) model.ToolDefinition {
	modelField := map[string]any{
		"type":        "string",
		"description": "生图模型档位名称；省略时使用默认档位。",
	}
	if len(models) > 0 {
		aliases := make([]string, 0, len(models))
		notes := make([]string, 0, len(models))
		for _, m := range models {
			aliases = append(aliases, m.Alias)
			label := m.Alias
			if m.Alias == defaultAlias {
				label += "（默认）"
			}
			if strings.TrimSpace(m.Description) != "" {
				label += "：" + strings.TrimSpace(m.Description)
			} else if m.Model != "" {
				label += "：" + m.Model
			}
			notes = append(notes, label)
		}
		modelField["enum"] = aliases
		modelField["description"] = "生图模型档位；省略时默认 " + defaultAlias + "。可选：" + strings.Join(notes, "；")
	}

	def := tools.Define(
		ToolName,
		"根据文字描述生成图片，或基于已有图片继续修改、重绘与合成。不传 images 为文生图，传 images（1 到 16 张）为以图改图或参考图合成。生成的图片保存在本机并立即可供你查看验收，不会自动发到聊天；需要分享时，用返回的站内 url 以 ![说明](url) 写入 send_message 或 save_artifact，也可传入 workspace(action=import) 继续加工。",
		map[string]any{
			"prompt": tools.Text("画面描述或修改指令，原样传给生图模型。"),
			"model":  modelField,
			"images": map[string]any{
				"type":     "array",
				"maxItems": MaxRefImages,
				"items":    map[string]string{"type": "string"},
				"description": "可选参考图列表（OpenAI Images API 最多支持 16 张）。每项填站内图片地址（如 /api/chat-images/...、/api/generated-images/...）或浏览器截图的 tool_run_id。连续改图时将上一版生成图放在首位。",
			},
			"mask": tools.Text("可选透明遮罩站内图片地址（PNG），仅在传入 images 时生效，透明区域表示优先重绘部分。"),
			"continue_edit": map[string]any{
				"type":        "boolean",
				"description": "默认 true。当 images[0] 是历史生成图且存有兼容的连续改图状态时自动附带以保持主体一致；设为 false 可主动脱离旧状态大幅重绘。",
			},
			"size": tools.Text("输出尺寸，如 auto、1024x1024、1536x1024、1024x1536，或 GPT-Image-2+ 支持的 16 倍数自定义宽高（每边不超过 3840、长宽比 1:3 到 3:1）。省略使用默认设置。"),
			"quality": map[string]any{
				"type":        "string",
				"enum":        []string{"auto", "low", "medium", "high", "xhigh", "max"},
				"description": "画面质量档位，越高越精细且消耗更多输出 token。省略使用默认设置。",
			},
			"background": map[string]any{
				"type":        "string",
				"enum":        []string{"auto", "transparent", "opaque"},
				"description": "背景设置；transparent 仅支持 png 或 webp 输出。",
			},
			"output_format": map[string]any{
				"type":        "string",
				"enum":        []string{"png", "jpeg", "webp"},
				"description": "输出位图格式，默认按配置（建议 png）。",
			},
			"output_compression": map[string]any{
				"type":        "integer",
				"minimum":     0,
				"maximum":     100,
				"description": "压缩质量（0 到 100），仅 jpeg 或 webp 时生效。",
			},
			"n": map[string]any{
				"type":        "integer",
				"minimum":     1,
				"description": "单次生成张数，默认 1。",
			},
			"moderation": map[string]any{
				"type":        "string",
				"enum":        []string{"auto", "low"},
				"description": "内容审核严格度，原样透传给供应商。",
			},
		},
		"prompt",
	)
	return tools.Deferred(def, "creative_media", "根据文字描述生成图片，或基于聊天、作品与浏览器中的已有图片继续修改和合成")
}

// Prepared 保存本地控制选项与已合并配置默认值的原生请求字段。
// 未在本地显式列举的供应商原生参数也随 Params 保留并透传。
type Prepared struct {
	Option       ModelOption
	Prompt       string
	Images       []string
	Mask         string
	ContinueEdit bool
	Size         string
	Quality      string
	OutputFormat string
	N            int
	Params       map[string]any
}

// Prepare 校验参数、选中模型档位并将配置默认值仅补入省略字段。
func Prepare(raw string, models map[string]ModelOption, defaultAlias string) (Prepared, error) {
	var local struct {
		Prompt            string   `json:"prompt"`
		Model             string   `json:"model"`
		Images            []string `json:"images"`
		Mask              string   `json:"mask"`
		ContinueEdit      *bool    `json:"continue_edit"`
		Size              string   `json:"size"`
		Quality           string   `json:"quality"`
		Background        string   `json:"background"`
		OutputFormat      string   `json:"output_format"`
		OutputCompression *int     `json:"output_compression"`
		N                 *int     `json:"n"`
		Moderation        string   `json:"moderation"`
	}
	if err := json.Unmarshal([]byte(raw), &local); err != nil {
		return Prepared{}, fmt.Errorf("生图参数格式不正确")
	}
	var body map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || body == nil {
		return Prepared{}, fmt.Errorf("生图参数格式不正确")
	}
	prompt := strings.TrimSpace(local.Prompt)
	if prompt == "" {
		return Prepared{}, fmt.Errorf("prompt 不能为空")
	}
	alias := strings.TrimSpace(local.Model)
	if alias == "" {
		alias = defaultAlias
	}
	opt, ok := models[alias]
	if !ok {
		names := make([]string, 0, len(models))
		for k := range models {
			names = append(names, k)
		}
		slices.Sort(names)
		return Prepared{}, fmt.Errorf("未知的生图模型档位 %q，可选：%s", alias, strings.Join(names, "、"))
	}
	if len(local.Images) > MaxRefImages {
		return Prepared{}, fmt.Errorf("单次最多传入 %d 张参考图（OpenAI Images API 上限）", MaxRefImages)
	}
	refs := make([]string, 0, len(local.Images))
	for _, src := range local.Images {
		src = strings.TrimSpace(src)
		if src == "" {
			return Prepared{}, fmt.Errorf("images 中不能包含空地址")
		}
		refs = append(refs, src)
	}
	mask := strings.TrimSpace(local.Mask)
	if mask != "" && len(refs) == 0 {
		return Prepared{}, fmt.Errorf("指定 mask 时必须同时提供 images")
	}

	// 先拷贝配置默认参数，再由本次调用的原生参数覆盖，保证显式输入永不被悄悄改写。
	params := map[string]any{}
	if len(opt.Options) > 0 {
		maps.Copy(params, opt.Options)
	}
	for _, key := range []string{"model", "images", "mask", "continue_edit"} {
		delete(body, key)
	}
	// 拦截会改变响应协议或由 Drop By 内部管理的字段，防止已付费生成却无法按 JSON 解码或绕过状态控制。
	if rawStream, exists := body["stream"]; exists && rawStream != nil {
		if b, ok := rawStream.(bool); !ok || b {
			return Prepared{}, fmt.Errorf("当前仅支持非流式完整响应，不支持 stream=true")
		}
		delete(body, "stream")
	}
	if rawPartial, exists := body["partial_images"]; exists && rawPartial != nil {
		if n, ok := asInt(rawPartial); !ok || n != 0 {
			return Prepared{}, fmt.Errorf("当前不支持流式部分图 partial_images")
		}
		delete(body, "partial_images")
	}
	if rawState, exists := body["encrypted_edit_state"]; exists && rawState != nil {
		return Prepared{}, fmt.Errorf("encrypted_edit_state 由系统按参考图自动管理，请使用 continue_edit 控制是否沿用")
	}
	if rawRF, exists := body["response_format"]; exists && rawRF != nil {
		if rf, ok := asString(rawRF); !ok || rf != "b64_json" {
			return Prepared{}, fmt.Errorf("当前仅支持 b64_json 响应格式以持久化到本地")
		}
	}
	if rawMarkup, exists := body["markup"]; exists && rawMarkup != nil {
		return Prepared{}, fmt.Errorf("当前不支持标注引导改图参数 markup")
	}
	for k, v := range body {
		if v == nil {
			continue
		}
		params[k] = v
	}
	params["prompt"] = local.Prompt
	params["model"] = opt.Model

	size, _ := asString(params["size"])
	if size != "" && size != "auto" {
		if _, _, err := ParseSize(size); err != nil {
			return Prepared{}, err
		}
	}
	quality, _ := asString(params["quality"])
	if quality != "" {
		switch quality {
		case "auto", "low", "medium", "high", "xhigh", "max":
		default:
			return Prepared{}, fmt.Errorf("quality 可选 auto、low、medium、high、xhigh、max")
		}
	}
	format, _ := asString(params["output_format"])
	if format != "" {
		switch format {
		case "png", "jpeg", "webp":
		default:
			return Prepared{}, fmt.Errorf("output_format 首期仅支持 png、jpeg、webp")
		}
	}
	bg, _ := asString(params["background"])
	if bg != "" {
		switch bg {
		case "auto", "transparent", "opaque":
		default:
			return Prepared{}, fmt.Errorf("background 可选 auto、transparent、opaque")
		}
		if bg == "transparent" && format == "jpeg" {
			return Prepared{}, fmt.Errorf("background=transparent 不能与 output_format=jpeg 同时使用，请改用 png 或 webp")
		}
	}
	if rawComp, exists := params["output_compression"]; exists {
		comp, ok := asInt(rawComp)
		if !ok || comp < 0 || comp > 100 {
			return Prepared{}, fmt.Errorf("output_compression 必须为 0 到 100 的整数")
		}
		params["output_compression"] = comp
	}
	n := 1
	if rawN, exists := params["n"]; exists {
		parsedN, ok := asInt(rawN)
		if !ok || parsedN < 1 {
			return Prepared{}, fmt.Errorf("n 必须为正整数")
		}
		n = parsedN
		params["n"] = n
	}
	if mod, _ := asString(params["moderation"]); mod != "" {
		if mod != "auto" && mod != "low" {
			return Prepared{}, fmt.Errorf("moderation 可选 auto 或 low")
		}
	}

	continueEdit := true
	if local.ContinueEdit != nil {
		continueEdit = *local.ContinueEdit
	}
	return Prepared{
		Option:       opt,
		Prompt:       local.Prompt,
		Images:       refs,
		Mask:         mask,
		ContinueEdit: continueEdit,
		Size:         size,
		Quality:      quality,
		OutputFormat: format,
		N:            n,
		Params:       params,
	}, nil
}

// ParseSize 校验 WxH 尺寸（兼容 1024x1024 等标准值与 GPT-Image-2+ 16 倍数自定义尺寸）。
func ParseSize(s string) (int, int, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(s)), "x")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("size 格式应为 auto 或 宽x高（如 1024x1024）")
	}
	w, errW := strconv.Atoi(parts[0])
	h, errH := strconv.Atoi(parts[1])
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("size 宽高必须为正整数")
	}
	if w > 3840 || h > 3840 || w%16 != 0 || h%16 != 0 {
		return 0, 0, fmt.Errorf("size 宽高须为 16 的倍数且不超过 3840")
	}
	if w > h*3 || h > w*3 {
		return 0, 0, fmt.Errorf("size 长宽比须在 1:3 到 3:1 之间")
	}
	return w, h, nil
}

// ValidateDefaultOptions 在启动阶段校验 config.yaml 中 image.models.<alias>.options 的合法性。
func ValidateDefaultOptions(opts map[string]any) error {
	if len(opts) == 0 {
		return nil
	}
	for _, reserved := range []string{"model", "prompt", "image", "images", "mask", "markup", "encrypted_edit_state", "stream", "partial_images", "response_format"} {
		if _, ok := opts[reserved]; ok {
			return fmt.Errorf("options.%s 由系统或单次生图请求控制，请勿写在默认 options 中", reserved)
		}
	}
	if raw, ok := opts["size"]; ok {
		s, ok := asString(raw)
		if !ok || (s != "auto" && func() bool { _, _, e := ParseSize(s); return e != nil }()) {
			return fmt.Errorf("options.size 无效")
		}
	}
	if raw, ok := opts["quality"]; ok {
		q, ok := asString(raw)
		if !ok || !slices.Contains([]string{"auto", "low", "medium", "high", "xhigh", "max"}, q) {
			return fmt.Errorf("options.quality 可选 auto、low、medium、high、xhigh、max")
		}
	}
	if raw, ok := opts["output_format"]; ok {
		f, ok := asString(raw)
		if !ok || !slices.Contains([]string{"png", "jpeg", "webp"}, f) {
			return fmt.Errorf("options.output_format 首期仅支持 png、jpeg、webp")
		}
	}
	if raw, ok := opts["background"]; ok {
		bg, ok := asString(raw)
		if !ok || !slices.Contains([]string{"auto", "transparent", "opaque"}, bg) {
			return fmt.Errorf("options.background 可选 auto、transparent、opaque")
		}
		if f, _ := asString(opts["output_format"]); bg == "transparent" && f == "jpeg" {
			return fmt.Errorf("options.background=transparent 不能与 output_format=jpeg 同用")
		}
	}
	if raw, ok := opts["output_compression"]; ok {
		c, ok := asInt(raw)
		if !ok || c < 0 || c > 100 {
			return fmt.Errorf("options.output_compression 须为 0 到 100 的整数")
		}
	}
	if raw, ok := opts["n"]; ok {
		n, ok := asInt(raw)
		if !ok || n < 1 {
			return fmt.Errorf("options.n 须为正整数")
		}
	}
	if raw, ok := opts["moderation"]; ok {
		m, ok := asString(raw)
		if !ok || (m != "auto" && m != "low") {
			return fmt.Errorf("options.moderation 可选 auto 或 low")
		}
	}
	return nil
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return strings.TrimSpace(s), ok
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		if f, err := n.Float64(); err == nil && f == float64(int(f)) {
			return int(f), true
		}
		return 0, false
	default:
		return 0, false
	}
}
