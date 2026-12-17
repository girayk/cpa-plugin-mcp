package main

import (
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	pluginID                     = "mcp-bridge"
	pluginName                   = "MCP Bridge"
	pluginVersion                = "1.0.1"
	pluginRepo                   = "https://github.com/girayk/cpa-plugin-mcp"
	defaultMaxHandoffs           = 50
	defaultManagementBaseURL     = "http://127.0.0.1:8317"
	defaultDiscoveryCacheSeconds = 30
)

type mcpConfig struct {
	Enabled               bool   `yaml:"enabled" json:"enabled"`
	CouncilModel          string `yaml:"council_model" json:"council_model"`
	CouncilFastModel      string `yaml:"council_fast_model" json:"council_fast_model"`
	SmartRouterModel      string `yaml:"smart_router_model" json:"smart_router_model"`
	SmartMaxModel         string `yaml:"smart_max_model" json:"smart_max_model"`
	ReviewModel           string `yaml:"review_model" json:"review_model"`
	HandoffStorePath      string `yaml:"handoff_store_path" json:"handoff_store_path"`
	MaxHandoffs           int    `yaml:"max_handoffs" json:"max_handoffs"`
	ManagementBaseURL     string `yaml:"management_base_url" json:"management_base_url"`
	DiscoveryCacheSeconds int    `yaml:"discovery_cache_seconds" json:"discovery_cache_seconds"`
}

func defaultHandoffStorePath() (string, string) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", "user home directory unavailable; handoff store is running in memory only"
	}
	return filepath.Join(home, ".cli-proxy-api", "plugin-data", pluginID, "handoffs.json"), ""
}

func defaultMCPConfig() mcpConfig {
	storePath, _ := defaultHandoffStorePath()
	return mcpConfig{
		Enabled:               true,
		CouncilModel:          "council",
		CouncilFastModel:      "council-fast",
		SmartRouterModel:      "smart-auto",
		SmartMaxModel:         "auto-max",
		ReviewModel:           "auto-review",
		HandoffStorePath:      storePath,
		MaxHandoffs:           defaultMaxHandoffs,
		ManagementBaseURL:     defaultManagementBaseURL,
		DiscoveryCacheSeconds: defaultDiscoveryCacheSeconds,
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
	cfg.HandoffStorePath = strings.TrimSpace(cfg.HandoffStorePath)
	if cfg.HandoffStorePath == "" {
		cfg.HandoffStorePath, _ = defaultHandoffStorePath()
	}
	if cfg.MaxHandoffs <= 0 {
		cfg.MaxHandoffs = defaultMaxHandoffs
	}
	cfg.ManagementBaseURL = strings.TrimSpace(cfg.ManagementBaseURL)
	if cfg.ManagementBaseURL == "" {
		cfg.ManagementBaseURL = defaultManagementBaseURL
	}
	if cfg.DiscoveryCacheSeconds < 0 {
		cfg.DiscoveryCacheSeconds = 0
	}
	return cfg, nil
}
