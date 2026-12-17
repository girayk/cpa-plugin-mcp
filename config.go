package main

import (
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	pluginID      = "mcp-bridge"
	pluginName    = "MCP Bridge"
	pluginVersion = "1.0.1"
	pluginRepo    = "https://github.com/girayk/cpa-plugin-mcp"
)

type mcpConfig struct {
	Enabled          bool   `yaml:"enabled" json:"enabled"`
	CouncilModel     string `yaml:"council_model" json:"council_model"`
	CouncilFastModel string `yaml:"council_fast_model" json:"council_fast_model"`
	SmartRouterModel string `yaml:"smart_router_model" json:"smart_router_model"`
	SmartMaxModel    string `yaml:"smart_max_model" json:"smart_max_model"`
	ReviewModel      string `yaml:"review_model" json:"review_model"`
}

func defaultMCPConfig() mcpConfig {
	return mcpConfig{
		Enabled:          true,
		CouncilModel:     "council",
		CouncilFastModel: "council-fast",
		SmartRouterModel: "smart-auto",
		SmartMaxModel:    "auto-max",
		ReviewModel:      "auto-review",
	}
}

func decodeMCPConfig(rawYAML []byte) (mcpConfig, error) {
	cfg := defaultMCPConfig()
	if len(strings.TrimSpace(string(rawYAML))) == 0 {
		return cfg, nil
	}
	if err := yaml.Unmarshal(rawYAML, &cfg); err != nil {
		return mcpConfig{}, err
	}
	if cfg.CouncilModel == "" {
		cfg.CouncilModel = "council"
	}
	if cfg.CouncilFastModel == "" {
		cfg.CouncilFastModel = "council-fast"
	}
	if cfg.SmartRouterModel == "" {
		cfg.SmartRouterModel = "smart-auto"
	}
	if cfg.SmartMaxModel == "" {
		cfg.SmartMaxModel = "auto-max"
	}
	if cfg.ReviewModel == "" {
		cfg.ReviewModel = "auto-review"
	}
	return cfg, nil
}
