package image

import (
	"fmt"
	"math"
	"unicode/utf8"
)

// Price 为 OpenAI GPT-Image 官方 Standard token 费率（纳美元/token）。
// 结算统一以整数纳美元累计并向上取整到微美元，与 model/openai/pricing.go 保持一致。
// 来源：https://developers.openai.com/api/docs/pricing
type Price struct {
	TextInput        int64
	CachedTextInput  int64
	ImageInput       int64
	CachedImageInput int64
	ImageOutput      int64
}

func PriceForModel(modelName string) (Price, error) {
	switch modelName {
	case "gpt-image-2.6-flare", "gpt-image-2.6-sunburst",
		"gpt-image-2.5-flare", "gpt-image-2.5-sunburst",
		"gpt-image-2":
		// $5/1M text in ($1.25 cached), $8/1M image in ($2 cached), $30/1M image out
		return Price{
			TextInput:        5_000,
			CachedTextInput:  1_250,
			ImageInput:       8_000,
			CachedImageInput: 2_000,
			ImageOutput:      30_000,
		}, nil
	default:
		return Price{}, fmt.Errorf("生图模型 %q 尚未登记官方费率，未发起收费调用", modelName)
	}
}

// Usage 对应 OpenAI Images API 响应中的 usage 字段。
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens,omitempty"`
	InputDetails struct {
		TextTokens        int `json:"text_tokens"`
		ImageTokens       int `json:"image_tokens"`
		CachedTokens      int `json:"cached_tokens,omitempty"`
		CachedTextTokens  int `json:"cached_text_tokens,omitempty"`
		CachedImageTokens int `json:"cached_image_tokens,omitempty"`
	} `json:"input_tokens_details"`
	OutputDetails struct {
		ImageTokens int `json:"image_tokens,omitempty"`
		TextTokens  int `json:"text_tokens,omitempty"`
	} `json:"output_tokens_details"`
}

// ReserveMicros 在发起外部生图请求前按尺寸、画质、张数与参考图数估算保守预留（微美元）。
func (p Price) ReserveMicros(prompt string, refImages int, size, quality string, n int) int64 {
	if n < 1 {
		n = 1
	}
	if refImages < 0 {
		refImages = 0
	}
	area := 1.5 // size 省略或 auto 时按 1536x1024 级面积保守估算
	if size != "" && size != "auto" {
		if w, h, err := ParseSize(size); err == nil {
			area = max(1.0, float64(w*h)/float64(1024*1024))
		}
	}
	var perImgOut int64
	switch quality {
	case "low":
		perImgOut = 1200
	case "medium":
		perImgOut = 3600
	case "xhigh":
		perImgOut = 12500
	case "max":
		perImgOut = 17500
	default: // "high"、"auto" 或省略按 high 保守预留
		perImgOut = 8500
	}
	textIn := max(int64(64), int64(utf8.RuneCountInString(prompt))*2)
	imgIn := int64(refImages) * 2048
	outTok := int64(math.Ceil(float64(n) * float64(perImgOut) * area))
	nanos := textIn*p.TextInput + imgIn*p.ImageInput + outTok*p.ImageOutput
	return (nanos + 999) / 1000
}

// CostMicros 按响应返回的可信 usage 精准结算（微美元）；字段不一致时报错并保留预留。
func (p Price) CostMicros(u Usage, hadRefImages bool) (int64, error) {
	inD := u.InputDetails
	outD := u.OutputDetails
	if u.InputTokens < 0 || u.OutputTokens < 0 ||
		inD.TextTokens < 0 || inD.ImageTokens < 0 ||
		inD.CachedTokens < 0 || inD.CachedTextTokens < 0 || inD.CachedImageTokens < 0 ||
		outD.ImageTokens < 0 || outD.TextTokens < 0 {
		return 0, fmt.Errorf("生图接口返回的 token 用量存在负数，保留本次预算预留")
	}
	if u.TotalTokens > 0 && u.TotalTokens != u.InputTokens+u.OutputTokens {
		return 0, fmt.Errorf("生图接口返回的 total_tokens 与输入输出之和不一致，保留本次预算预留")
	}
	if (outD.ImageTokens > 0 || outD.TextTokens > 0) && outD.ImageTokens+outD.TextTokens != u.OutputTokens {
		return 0, fmt.Errorf("生图接口返回的 output_tokens_details 不一致，保留本次预算预留")
	}

	var inputNanos int64
	hasSplit := inD.TextTokens > 0 || inD.ImageTokens > 0
	if hasSplit {
		if inD.TextTokens+inD.ImageTokens != u.InputTokens {
			return 0, fmt.Errorf("生图接口返回的 input_tokens_details 不一致，保留本次预算预留")
		}
		if inD.CachedTextTokens > inD.TextTokens || inD.CachedImageTokens > inD.ImageTokens {
			return 0, fmt.Errorf("生图接口返回的缓存明细超出对应输入用量，保留本次预算预留")
		}
		cachedText, cachedImg := inD.CachedTextTokens, inD.CachedImageTokens
		if cachedText == 0 && cachedImg == 0 && inD.CachedTokens > 0 {
			if inD.CachedTokens > u.InputTokens {
				return 0, fmt.Errorf("生图接口返回的 cached_tokens 超出输入用量，保留本次预算预留")
			}
			// 仅给出总缓存量且未区分文/图时，按较保守的文优先折算，避免低估账单。
			cachedText = min(inD.CachedTokens, inD.TextTokens)
			cachedImg = min(inD.CachedTokens-cachedText, inD.ImageTokens)
		}
		inputNanos = int64(inD.TextTokens-cachedText)*p.TextInput +
			int64(cachedText)*p.CachedTextInput +
			int64(inD.ImageTokens-cachedImg)*p.ImageInput +
			int64(cachedImg)*p.CachedImageInput
	} else {
		if inD.CachedTokens > u.InputTokens {
			return 0, fmt.Errorf("生图接口返回的 cached_tokens 超出输入用量，保留本次预算预留")
		}
		rate, cachedRate := p.TextInput, p.CachedTextInput
		if hadRefImages {
			rate, cachedRate = p.ImageInput, p.CachedImageInput
		}
		inputNanos = int64(u.InputTokens-inD.CachedTokens)*rate + int64(inD.CachedTokens)*cachedRate
	}

	outputNanos := int64(u.OutputTokens) * p.ImageOutput
	return (inputNanos + outputNanos + 999) / 1000, nil
}
