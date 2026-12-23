package dropby

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"drop_by/internal/dropby/model/openai"
	imgtool "drop_by/internal/dropby/tools/image"
)

type imageModelConfig struct {
	Description string         `yaml:"description"`
	API         string         `yaml:"api"`
	Provider    string         `yaml:"provider"`
	Model       string         `yaml:"model"`
	Options     map[string]any `yaml:"options"`
}

type imageSettings struct {
	Default string                      `yaml:"default"`
	Timeout *string                     `yaml:"timeout"`
	Models  map[string]imageModelConfig `yaml:"models"`
	timeout time.Duration
}

func (s imageSettings) usesDefaultProvider() bool {
	for _, item := range s.Models {
		if item.Provider == "" || item.Provider == defaultModelProvider {
			return true
		}
	}
	return false
}

func (c *Config) resolveImage() error {
	s := &c.Image
	if s.Timeout != nil {
		d, err := time.ParseDuration(strings.TrimSpace(*s.Timeout))
		if err != nil || d <= 0 {
			return fmt.Errorf("image.timeout 须为正时长，例如 3m")
		}
		s.timeout = d
	}
	if len(s.Models) == 0 {
		if strings.TrimSpace(s.Default) != "" {
			return fmt.Errorf("image.default 指定了 %q，但 image.models 为空", s.Default)
		}
		return nil
	}
	aliases := make([]string, 0, len(s.Models))
	for alias, item := range s.Models {
		if strings.TrimSpace(alias) == "" || strings.ContainsAny(alias, " \t\r\n:") {
			return fmt.Errorf("image.models 键名 %q 无效，不能包含空白或冒号", alias)
		}
		if item.API == "" {
			item.API = imgtool.APIOpenAIImage
		}
		switch item.API {
		case imgtool.APIOpenAIImage:
		default:
			return fmt.Errorf("image.models.%s.api 不支持 %q，当前支持 %s", alias, item.API, imgtool.APIOpenAIImage)
		}
		if item.Provider == "" {
			item.Provider = defaultModelProvider
		}
		provider, ok := c.Models.Providers[item.Provider]
		if !ok || provider.Protocol != openai.Protocol {
			return fmt.Errorf("image.models.%s.provider 需要引用 models.providers 中的 %s 接入点", alias, openai.Protocol)
		}
		if strings.TrimSpace(item.Model) == "" {
			return fmt.Errorf("image.models.%s.model 不能为空", alias)
		}
		if _, err := imgtool.PriceForModel(item.Model); err != nil {
			return fmt.Errorf("image.models.%s.model：%w", alias, err)
		}
		if err := imgtool.ValidateDefaultOptions(item.Options); err != nil {
			return fmt.Errorf("image.models.%s：%w", alias, err)
		}
		s.Models[alias] = item
		aliases = append(aliases, alias)
	}
	slices.Sort(aliases)
	if strings.TrimSpace(s.Default) == "" {
		if len(aliases) == 1 {
			s.Default = aliases[0]
		} else {
			return fmt.Errorf("配置了多个 image.models 时请设置 image.default")
		}
	} else if _, ok := s.Models[s.Default]; !ok {
		return fmt.Errorf("image.default %q 未在 image.models 中声明", s.Default)
	}
	return nil
}

// ImageModelOptions 返回当前密钥齐备的生图模型有序清单、映射与生效默认档位。
func (c Config) ImageModelOptions() ([]imgtool.ModelOption, map[string]imgtool.ModelOption, string) {
	if len(c.Image.Models) == 0 {
		return nil, nil, ""
	}
	aliases := make([]string, 0, len(c.Image.Models))
	for alias := range c.Image.Models {
		aliases = append(aliases, alias)
	}
	slices.Sort(aliases)
	var list []imgtool.ModelOption
	byAlias := make(map[string]imgtool.ModelOption, len(aliases))
	for _, alias := range aliases {
		item := c.Image.Models[alias]
		p, ok := c.Models.Providers[item.Provider]
		if !ok || p.apiKey == "" {
			continue
		}
		opt := imgtool.ModelOption{
			Alias:       alias,
			Description: item.Description,
			API:         item.API,
			Provider:    item.Provider,
			Model:       item.Model,
			Options:     item.Options,
		}
		list = append(list, opt)
		byAlias[alias] = opt
	}
	if len(list) == 0 {
		return nil, nil, ""
	}
	def := c.Image.Default
	if _, ok := byAlias[def]; !ok {
		def = list[0].Alias
	}
	return list, byAlias, def
}

func (c Config) ImageReady() bool {
	list, _, _ := c.ImageModelOptions()
	return len(list) > 0
}

func (c Config) ImageTimeout() time.Duration {
	if c.Image.timeout > 0 {
		return c.Image.timeout
	}
	return c.ModelRequestTimeout
}
