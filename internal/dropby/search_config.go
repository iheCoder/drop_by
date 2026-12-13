package dropby

import (
	"fmt"

	"drop_by/internal/dropby/model/openai"
)

// base_url / api_key 仍属于 DeepSeek。OpenAI 引用已有的模型接入点，
// 从而独立切换搜索和读页时，不会把一家服务的密钥送给另一家。
type searchSettings struct {
	Provider      string `yaml:"provider"`
	FetchProvider string `yaml:"fetch_provider"`
	OpenAI        struct {
		Provider        string         `yaml:"provider"`
		Model           string         `yaml:"model"`
		Options         map[string]any `yaml:"options"`
		Tool            map[string]any `yaml:"web_search"`
		maxOutputTokens int
	} `yaml:"openai"`
}

func (c *Config) resolveSearch() error {
	s := &c.Search
	if s.Provider == "" {
		s.Provider = "deepseek"
	}
	// 老配置的搜索和正文接口都继续使用。单独选 OpenAI 时，只有明确
	// 配了读页才再访问 DeepSeek，避免悄悄调用已停用的账户。
	if s.FetchProvider == "" {
		s.FetchProvider = "deepseek"
		if s.Provider == "openai" {
			s.FetchProvider = "none"
		}
	}
	if s.FetchProvider != "deepseek" && s.FetchProvider != "none" {
		return fmt.Errorf("search.fetch_provider 可选 deepseek 或 none")
	}
	switch s.Provider {
	case "deepseek":
		return nil
	case "openai":
	default:
		return fmt.Errorf("search.provider 可选 deepseek 或 openai")
	}

	search := &s.OpenAI
	if search.Provider == "" {
		search.Provider = defaultModelProvider
	}
	if c.Models.Providers[search.Provider].Protocol != openai.Protocol {
		return fmt.Errorf("search.openai.provider 需要引用 models.providers 中的 openai_responses 接入点")
	}
	if search.Model == "" {
		search.Model = "gpt-6-luna"
	}
	if _, err := openai.PriceForModel(search.Model); err != nil {
		return fmt.Errorf("search.openai.model：%w", err)
	}
	limit, err := openai.ValidateOptions(search.Options)
	if err != nil {
		return fmt.Errorf("search.openai：%w", err)
	}
	search.maxOutputTokens = limit
	if _, ok := search.Options["tool_choice"]; ok {
		return fmt.Errorf("search.openai.options.tool_choice 由搜索请求设置")
	}
	if _, ok := search.Tool["type"]; ok {
		return fmt.Errorf("search.openai.web_search.type 由搜索请求设置")
	}
	return nil
}

func (c Config) SearchReady() bool {
	if c.Search.Provider != "openai" {
		return c.SearchKey != ""
	}
	if c.Models.Providers[c.Search.OpenAI.Provider].apiKey != "" {
		return true
	}
	// 主模型使用自己的接入点。独立搜索账户缺少密钥时，仍可直接搜索。
	for _, scene := range []modelScene{sceneChat, sceneResearch, sceneExploration} {
		if p := c.Models.route(scene); p.apiKey != "" && p.nativeWebEnabled() {
			return true
		}
		for _, item := range c.Models.pools[scene] {
			if p := c.Models.Providers[item.Provider]; p.apiKey != "" && p.nativeWebEnabled() {
				return true
			}
		}
	}
	return false
}

func (c Config) fetchReady() bool {
	return c.Search.FetchProvider != "none" && c.SearchKey != ""
}
