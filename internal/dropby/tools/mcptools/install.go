package mcptools

import (
	"time"

	"drop_by/internal/dropby/tools/workspace"
)

type InstallArgs struct {
	Name    string            `json:"name"`
	Origin  string            `json:"origin"`
	Version string            `json:"version"`
	URL     string            `json:"url"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Setup   string            `json:"setup"`
	Timeout *int              `json:"timeout_seconds"`
	Update  bool              `json:"update"`
}

func (a InstallArgs) Config(sandbox *workspace.Sandbox) Config {
	cfg := Config{RemoteURL: a.URL, Command: a.Command, Args: a.Args, Env: a.Env, Sandbox: sandbox}
	if a.Timeout != nil {
		timeout := time.Duration(*a.Timeout) * time.Second
		cfg.Timeout = &timeout
	}
	return cfg
}
