package dropby

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"drop_by/internal/dropby/tools/browser"
	"drop_by/internal/dropby/tools/market"
	"drop_by/internal/dropby/tools/mcptools"
	"drop_by/internal/dropby/tools/workspace"
	"gopkg.in/yaml.v3"
)

// 两条线都按本次模型扣除输出预留后的输入容量计算。
type windowPolicy struct {
	ReminderPercent  float64 `yaml:"reminder_percent"`
	ReminderGrowth   float64 `yaml:"reminder_growth_points"`
	CompactPercent   float64 `yaml:"compact_percent"`
	ConsecutiveLimit int     `yaml:"max_consecutive_compactions"`
}

func defaultWindowPolicy() windowPolicy {
	return windowPolicy{ReminderPercent: 55, ReminderGrowth: 5, CompactPercent: 85, ConsecutiveLimit: 3}
}

func (cfg Config) windowPolicy() windowPolicy {
	if cfg.Window == (windowPolicy{}) {
		return defaultWindowPolicy()
	}
	return cfg.Window
}

type capabilityConfig struct {
	Market    market.Config              `yaml:"market"`
	Workspace workspace.Config           `yaml:"workspace"`
	MCP       map[string]mcptools.Config `yaml:"mcp_servers"`
}

type voiceSettings struct {
	Provider        string        `yaml:"provider"`
	SpeechEagerness string        `yaml:"speech_eagerness"`
	ConnectTimeout  time.Duration `yaml:"connect_timeout"`
}

type Config struct {
	Voice                  voiceSettings
	Capabilities           capabilityConfig
	Browser                browser.Config
	Window                 windowPolicy
	Models                 modelConfig
	Address, DataDir       string
	SearchURL, SearchKey   string
	Search                 searchSettings
	Image                  imageSettings
	ModelRequestTimeout    time.Duration
	AppActionTimeout       time.Duration
	ChatRetryInterval      time.Duration
	ExploreInterval        time.Duration
	GroupAutoReplyLimit    int
	GroupReplyWaitPercent  int
	UserMemoryInterval     time.Duration
	WeeklyBudgetMicros     int64
	TemporaryBudgetMicros  int64
	TemporaryBudgetUntil   time.Time
	ExplorationShare       float64
	ExplorationWindow      time.Duration
	ExplorationWindowShare float64
	ToolCostMicros         int64
}

type configFile struct {
	Voice voiceSettings `yaml:"voice"`
	// 试用版旧字段只在读入 YAML 时识别，避免升级后无法启动。
	Capabilities struct {
		Options            capabilityConfig `yaml:",inline"`
		LegacySkillLibrary string           `yaml:"skill_library"`
		LegacySuggestions  *int             `yaml:"suggestions"`
	} `yaml:"capabilities"`
	Browser struct {
		Enabled       bool    `yaml:"enabled"`
		Profile       *string `yaml:"profile"`
		TokenFile     *string `yaml:"token_file"`
		Worker        *string `yaml:"worker"`
		ShutdownGrace *string `yaml:"shutdown_grace"`
		EventCapacity int     `yaml:"event_capacity"`
	} `yaml:"browser"`
	UserMemory struct {
		ReviewInterval *string `yaml:"review_interval"`
	} `yaml:"user_memory"`
	Window windowPolicy `yaml:"context_window"`
	Models struct {
		Providers map[string]modelProvider `yaml:"providers"`
		Scenes    map[modelScene]struct {
			modelSettings `yaml:",inline"`
			Candidates    []modelCandidate `yaml:"candidates"`
			Mode          *actionMode      `yaml:"mode"`
		} `yaml:"scenes"`
	} `yaml:"models"`
	GroupChat struct {
		ReplyWaitPercent *int `yaml:"reply_wait_percent"`
		AutoReplyLimit   *int `yaml:"auto_reply_limit"`
	} `yaml:"group_chat"`
	LegacyGroupWaitPercent *int `yaml:"group_reply_wait_percent"`
	Server                 struct {
		Address *string `yaml:"address"`
		DataDir *string `yaml:"data_dir"`
	} `yaml:"server"`
	Search struct {
		Settings searchSettings `yaml:",inline"`
		BaseURL  *string        `yaml:"base_url"`
		APIKey   *string        `yaml:"api_key"`
	} `yaml:"search"`
	Image  imageSettings `yaml:"image"`
	Budget struct {
		WeeklyUSD              *float64 `yaml:"weekly_usd"`
		TemporaryUSD           *float64 `yaml:"temporary_usd"`
		TemporaryUntil         *string  `yaml:"temporary_until"`
		ExplorationShare       *float64 `yaml:"exploration_share"`
		ExplorationWindow      *string  `yaml:"exploration_window"`
		ExplorationWindowShare *float64 `yaml:"exploration_window_share"`
	} `yaml:"budget"`
	AppActionTimeout    *string `yaml:"app_action_timeout"`
	ModelRequestTimeout *string `yaml:"model_request_timeout"`
	ChatRetryInterval   *string `yaml:"chat_retry_interval"`
	ExploreInterval     *string `yaml:"explore_interval"`
}

func LoadConfig() (Config, error) {
	path := os.Getenv("DROPBY_CONFIG")
	file, err := os.Open(firstValue(path, "config.yaml"))
	if errors.Is(err, os.ErrNotExist) && path == "" {
		return configFile{Window: defaultWindowPolicy()}.resolve(os.Getenv)
	}
	if err != nil {
		return Config{}, fmt.Errorf("打开应用配置：%w", err)
	}
	defer file.Close()
	cfg, err := decodeConfig(file, os.Getenv)
	if err != nil {
		return Config{}, fmt.Errorf("应用配置 %s：%w", file.Name(), err)
	}
	return cfg, nil
}

func decodeConfig(file io.Reader, getenv func(string) string) (Config, error) {
	raw, err := readConfigFile(file)
	if err != nil {
		return Config{}, err
	}
	return raw.resolve(getenv)
}

func readConfigFile(file io.Reader) (configFile, error) {
	raw := configFile{Window: defaultWindowPolicy()}
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&raw); err != nil {
		// YAML 的类型错误可能回显原始值，配置允许密钥，日志只显示行/字段校验提示。
		return configFile{}, fmt.Errorf("需要有效的 YAML，请检查重复字段、字段名和类型")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return configFile{}, fmt.Errorf("只接受一份 YAML 文档")
	}
	return raw, nil
}

func (raw configFile) resolve(getenv func(string) string) (Config, error) {
	c := Config{
		Voice:                 raw.Voice,
		Capabilities:          raw.Capabilities.Options,
		Window:                raw.Window,
		Models:                modelConfig{Providers: raw.Models.Providers, Scenes: make(map[modelScene]modelSettings), pools: make(map[modelScene][]modelCandidate)},
		GroupReplyWaitPercent: 80,
		GroupAutoReplyLimit:   10,
		Address:               fileValue(raw.Server.Address, getenv("DROPBY_ADDR"), "127.0.0.1:8090"),
		DataDir:               fileValue(raw.Server.DataDir, getenv("DROPBY_DATA_DIR"), "data"),
		Search:                raw.Search.Settings,
		Image:                 raw.Image,
		SearchURL:             fileValue(raw.Search.BaseURL, getenv("DROPBY_SEARCH_URL"), "https://api.deepseek.com/v1/tools"),
		SearchKey:             fileValue(raw.Search.APIKey, getenv("DROPBY_SEARCH_KEY"), getenv("DEEPSEEK_API_KEY")),
		ToolCostMicros:        750,
	}
	if c.Voice.ConnectTimeout < 0 {
		return c, errors.New("voice.connect_timeout 不能为负数")
	}
	switch c.Voice.SpeechEagerness {
	case "", "low", "medium", "high":
	default:
		// 接入点可以扩展可选值。提醒排查拼写，保留用户显式选项。
		slog.Warn("voice.speech_eagerness 不在已知的 low、medium、high 中，将原样传递", "value", c.Voice.SpeechEagerness)
	}
	if timeout := c.Capabilities.Market.Timeout; timeout != nil && *timeout < 0 {
		return c, errors.New("capabilities.market.timeout 不能为负数")
	}
	if c.Capabilities.Workspace.Timeout < 0 {
		return c, errors.New("capabilities.workspace.timeout 不能为负数")
	}
	for name, server := range c.Capabilities.MCP {
		if server.Timeout != nil && *server.Timeout < 0 {
			return c, errors.New("MCP 服务 timeout 不能为负数")
		}
		if strings.TrimSpace(name) == "" || strings.Contains(name, ":") || (strings.TrimSpace(server.Command) == "") == (strings.TrimSpace(server.RemoteURL) == "") {
			return c, errors.New("capabilities.mcp_servers 需要不含冒号的服务名，在 command 和 url 中选一种")
		}
	}
	if raw.Capabilities.LegacySkillLibrary != "" {
		slog.Warn("capabilities.skill_library 已停用，已登记的技能继续保留，其他包请在个人中心导入或放入数据目录的 skills 文件夹")
	}
	if n := raw.Capabilities.LegacySuggestions; n != nil && *n > 0 {
		slog.Warn("capabilities.suggestions 已停用，成员可主动查找技能，聊天仍支持 / 点名")
	}
	// 服务启用与实际连接是两件事。未启用时不需要 Node、浏览器、扩展或配对值。
	if raw.Browser.Enabled {
		grace, err := time.ParseDuration(fileValue(raw.Browser.ShutdownGrace, "3s"))
		if err != nil || grace <= 0 {
			return c, fmt.Errorf("browser.shutdown_grace 须为正时长")
		}
		c.Browser = browser.Config{
			Enabled:       true,
			Endpoint:      "extension://chrome/" + fileValue(raw.Browser.Profile, "Default"),
			Worker:        fileValue(raw.Browser.Worker, "internal/dropby/tools/browser/main.mjs"),
			TokenFile:     fileValue(raw.Browser.TokenFile, getenv("DROPBY_BROWSER_TOKEN_FILE"), filepath.Join(c.DataDir, "browser-experiment.token")),
			ShutdownGrace: grace,
			EventCapacity: raw.Browser.EventCapacity,
		}
	}
	p := c.Window
	if !(0 <= p.ReminderPercent && p.ReminderPercent < p.CompactPercent && p.CompactPercent <= 100 && p.ReminderGrowth > 0 && !math.IsInf(p.ReminderGrowth, 0) && p.ConsecutiveLimit > 0) {
		return c, fmt.Errorf("context_window 需要 0 ≤ reminder_percent < compact_percent ≤ 100，提醒增长量和连续次数须为正数")
	}
	for scene, settings := range raw.Models.Scenes {
		c.Models.Scenes[scene] = settings.modelSettings
		if settings.Mode != nil {
			if c.Models.modes == nil {
				c.Models.modes = make(map[modelScene]actionMode)
			}
			c.Models.modes[scene] = *settings.Mode
		}
		if settings.Candidates != nil {
			if len(settings.Candidates) == 0 || settings.Provider != "" || settings.Model != "" || settings.Options != nil || settings.ContextTokenBudget != 0 {
				return c, fmt.Errorf("models.scenes.%s 请使用单模型配置或非空 candidates 列表", scene)
			}
			c.Models.pools[scene] = settings.Candidates
		}
	}
	if raw.GroupChat.AutoReplyLimit != nil {
		c.GroupAutoReplyLimit = *raw.GroupChat.AutoReplyLimit
	}
	// 已发布版本的顶层等待概率仍可读取，显式的新配置优先。
	waitPercent := raw.GroupChat.ReplyWaitPercent
	if waitPercent == nil {
		waitPercent = raw.LegacyGroupWaitPercent
	}
	if waitPercent != nil {
		c.GroupReplyWaitPercent = *waitPercent
		if c.GroupReplyWaitPercent < 0 || c.GroupReplyWaitPercent > 100 {
			return c, fmt.Errorf("group_chat.reply_wait_percent 应在 0 到 100 之间")
		}
	}
	// 已经配置周额度时，旧的日额度不会影响启动。只有旧配置时告知用户迁移。
	if raw.Budget.WeeklyUSD == nil && getenv("DROPBY_DAILY_BUDGET_USD") != "" && getenv("DROPBY_WEEKLY_BUDGET_USD") == "" {
		return c, fmt.Errorf("DROPBY_DAILY_BUDGET_USD 是旧的每日额度配置，请设置 budget.weekly_usd 或 DROPBY_WEEKLY_BUDGET_USD")
	}
	var err error
	c.WeeklyBudgetMicros, err = budgetMicros(raw.Budget.WeeklyUSD, firstValue(getenv("DROPBY_WEEKLY_BUDGET_USD"), "20"))
	if err != nil {
		return c, fmt.Errorf("budget.weekly_usd / DROPBY_WEEKLY_BUDGET_USD 必须在 0 到 1000 之间")
	}
	// 临时额度带截止时间。过期后自动回到正常周额度。
	if v := getenv("DROPBY_TEMPORARY_BUDGET_USD"); raw.Budget.TemporaryUSD != nil || v != "" {
		amount, amountErr := budgetMicros(raw.Budget.TemporaryUSD, v)
		until, dateErr := time.Parse(time.RFC3339, fileValue(raw.Budget.TemporaryUntil, getenv("DROPBY_TEMPORARY_BUDGET_UNTIL")))
		if amountErr != nil || dateErr != nil {
			return c, fmt.Errorf("临时预算需要有效金额与带时区的截止时间")
		}
		c.TemporaryBudgetMicros, c.TemporaryBudgetUntil = amount, until
	}
	c.AppActionTimeout, err = time.ParseDuration(fileValue(raw.AppActionTimeout, getenv("DROPBY_APP_ACTION_TIMEOUT"), defaultAppTimeout.String()))
	if err != nil || c.AppActionTimeout <= 0 {
		return c, fmt.Errorf("app_action_timeout / DROPBY_APP_ACTION_TIMEOUT 须为正时长")
	}
	c.ModelRequestTimeout, err = time.ParseDuration(fileValue(raw.ModelRequestTimeout, getenv("DROPBY_MODEL_REQUEST_TIMEOUT"), "5m"))
	if err != nil || c.ModelRequestTimeout <= 0 {
		return c, fmt.Errorf("model_request_timeout / DROPBY_MODEL_REQUEST_TIMEOUT 须为正时长，例如 5m")
	}
	c.UserMemoryInterval, err = time.ParseDuration(fileValue(raw.UserMemory.ReviewInterval, defaultUserMemoryInterval.String()))
	if err != nil || c.UserMemoryInterval <= 0 {
		return c, fmt.Errorf("user_memory.review_interval 须为正时长")
	}
	c.ChatRetryInterval, err = time.ParseDuration(fileValue(raw.ChatRetryInterval, getenv("DROPBY_CHAT_RETRY_INTERVAL"), "3m"))
	if err != nil || c.ChatRetryInterval <= 0 {
		return c, fmt.Errorf("chat_retry_interval / DROPBY_CHAT_RETRY_INTERVAL 须为正时长，例如 3m")
	}
	c.ExploreInterval, err = time.ParseDuration(fileValue(raw.ExploreInterval, getenv("DROPBY_EXPLORE_INTERVAL"), "30m"))
	if err != nil || c.ExploreInterval < time.Minute {
		return c, fmt.Errorf("explore_interval / DROPBY_EXPLORE_INTERVAL 至少为 1m")
	}
	// 探索额度是生效周额度的比例，不是另一笔写死的金额。窗口向后滚动，不按整点刷新。
	c.ExplorationShare, err = budgetShare(raw.Budget.ExplorationShare, firstValue(getenv("DROPBY_EXPLORATION_SHARE"), "0.4"))
	if err != nil {
		return c, fmt.Errorf("budget.exploration_share / DROPBY_EXPLORATION_SHARE 是自主探索可使用的周额度比例，须大于 0 且不超过 1")
	}
	c.ExplorationWindow, err = time.ParseDuration(fileValue(raw.Budget.ExplorationWindow, getenv("DROPBY_EXPLORATION_WINDOW"), "8h"))
	if err != nil || c.ExplorationWindow <= 0 {
		return c, fmt.Errorf("budget.exploration_window / DROPBY_EXPLORATION_WINDOW 是向后滚动的时长，例如 8h")
	}
	c.ExplorationWindowShare, err = budgetShare(raw.Budget.ExplorationWindowShare, firstValue(getenv("DROPBY_EXPLORATION_WINDOW_SHARE"), "0.25"))
	if err != nil {
		return c, fmt.Errorf("budget.exploration_window_share / DROPBY_EXPLORATION_WINDOW_SHARE 是一个滚动窗口可使用的探索周额度比例，须大于 0 且不超过 1")
	}
	// 本机单用户服务只绑定回环地址。
	host, _, err := net.SplitHostPort(c.Address)
	if err != nil || (host != "localhost" && (net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback())) {
		return c, fmt.Errorf("server.address / DROPBY_ADDR 必须绑定本机回环地址")
	}
	c.SearchURL, err = normalizeServiceURL(c.SearchURL)
	if err != nil {
		return c, fmt.Errorf("搜索服务地址：%w", err)
	}
	defaultSearch := c.Search.Provider == "openai" && (c.Search.OpenAI.Provider == "" || c.Search.OpenAI.Provider == defaultModelProvider)
	defaultImage := c.Image.usesDefaultProvider()
	if err = c.Models.resolve(getenv, defaultSearch || defaultImage); err != nil {
		return c, err
	}
	if err = c.resolveSearch(); err != nil {
		return c, err
	}
	err = c.resolveImage()
	return c, err
}

func budgetShare(configured *float64, fallback string) (float64, error) {
	var n float64
	var err error
	if configured != nil {
		n = *configured
	} else {
		n, err = strconv.ParseFloat(fallback, 64)
	}
	if err != nil || n <= 0 || n > 1 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("比例无效")
	}
	return n, nil
}

func budgetMicros(configured *float64, fallback string) (int64, error) {
	var n float64
	var err error
	if configured != nil {
		n = *configured
	} else {
		n, err = strconv.ParseFloat(fallback, 64)
	}
	if err != nil || n <= 0 || n > 1000 || math.IsNaN(n) {
		return 0, fmt.Errorf("额度须在 0 到 1000 之间")
	}
	return int64(n * 1e6), nil
}

func normalizeServiceURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("服务地址必须为有效的 HTTP(S) API 根地址")
	}
	if u.Scheme == "http" && u.Hostname() != "localhost" && (net.ParseIP(u.Hostname()) == nil || !net.ParseIP(u.Hostname()).IsLoopback()) {
		return "", fmt.Errorf("远程服务必须使用 HTTPS")
	}
	return strings.TrimRight(raw, "/"), nil
}

func firstValue(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func fileValue(value *string, fallback ...string) string {
	if value != nil {
		return *value
	}
	return firstValue(fallback...)
}

// weeklyBudgetAt 是用户没有保存自己的周额度时使用的金额。
func (c Config) weeklyBudgetAt(at time.Time) int64 {
	if c.TemporaryBudgetMicros > 0 && at.Before(c.TemporaryBudgetUntil) {
		return c.TemporaryBudgetMicros
	}
	return c.WeeklyBudgetMicros
}
