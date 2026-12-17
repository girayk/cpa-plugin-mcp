package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	companionStateAvailable    = "available"
	companionStateDisabled     = "disabled"
	companionStateNotInstalled = "not_installed"
	companionStateUnknown      = "unknown"

	companionProbeTimeout    = 1500 * time.Millisecond
	companionUnknownCacheTTL = 5 * time.Second
	maxCompanionBodyBytes    = 1 << 20 // 1 MiB

	llmCouncilEffectivePath      = "/v0/management/plugins/llm-council/effective-config"
	smartAutoRouterEffectivePath = "/v0/management/plugins/smart-auto-router/effective-config"
)

type companionModel struct {
	ID          string `json:"id"`
	Kind        string `json:"kind,omitempty"`
	Description string `json:"description,omitempty"`
	Fast        bool   `json:"fast,omitempty"`
	MinTier     string `json:"min_tier,omitempty"`
	ForceReview bool   `json:"force_review,omitempty"`
}

type companionStatus struct {
	PluginID  string           `json:"plugin_id"`
	State     string           `json:"state"`
	Enabled   bool             `json:"enabled"`
	Models    []string         `json:"models,omitempty"`
	Profiles  []companionModel `json:"profiles,omitempty"`
	CheckedAt string           `json:"checked_at,omitempty"`
	Note      string           `json:"note,omitempty"`
}

func (s companionStatus) isUnavailable() bool {
	return s.State == companionStateNotInstalled || s.State == companionStateDisabled
}

type companionsSnapshot struct {
	BaseURL         string          `json:"base_url"`
	LLMCouncil      companionStatus `json:"llm_council"`
	SmartAutoRouter companionStatus `json:"smart_auto_router"`
}

// companionProbeFunc allows unit tests to stub loopback HTTP discovery without network I/O.
type companionProbeFunc func(ctx context.Context, rawURL string, authHeaders http.Header) (statusCode int, body []byte, err error)

func defaultCompanionsSnapshot(baseURL, note string) companionsSnapshot {
	return companionsSnapshot{
		BaseURL: baseURL,
		LLMCouncil: companionStatus{
			PluginID: "llm-council",
			State:    companionStateUnknown,
			Note:     note,
		},
		SmartAutoRouter: companionStatus{
			PluginID: "smart-auto-router",
			State:    companionStateUnknown,
			Note:     note,
		},
	}
}

func validateLoopbackBaseURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return defaultManagementBaseURL, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("invalid management_base_url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("management_base_url must use http or https scheme")
	}
	if u.Host == "" {
		return "", fmt.Errorf("management_base_url must include a host")
	}
	host := strings.ToLower(u.Hostname())
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("management_base_url must be a loopback address (127.0.0.1, localhost, or ::1)")
		}
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("management_base_url must not contain credentials, query, or fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func defaultLoopbackProbe(ctx context.Context, rawURL string, authHeaders http.Header) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if authHeaders != nil {
		if v := strings.TrimSpace(authHeaders.Get("Authorization")); v != "" {
			req.Header.Set("Authorization", v)
		}
		if v := strings.TrimSpace(authHeaders.Get("X-Management-Key")); v != "" {
			req.Header.Set("X-Management-Key", v)
		}
	}
	client := &http.Client{
		Timeout: companionProbeTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCompanionBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func (p *mcpBridgePlugin) discoverCompanions(reqHeaders http.Header, forceRefresh bool) companionsSnapshot {
	nowFn := time.Now
	if p != nil && p.now != nil {
		nowFn = p.now
	}
	now := nowFn()

	cfg := defaultMCPConfig()
	var probe companionProbeFunc
	if p != nil {
		p.mu.Lock()
		cfg = p.config
		probe = p.probeHTTP
		ttl := time.Duration(cfg.DiscoveryCacheSeconds) * time.Second
		if !forceRefresh && ttl > 0 && p.hasCompanionsCache {
			age := now.Sub(p.companionsCachedAt)
			effectiveTTL := ttl
			if p.companionsCache.LLMCouncil.State == companionStateUnknown || p.companionsCache.SmartAutoRouter.State == companionStateUnknown {
				if effectiveTTL > companionUnknownCacheTTL {
					effectiveTTL = companionUnknownCacheTTL
				}
			}
			if age >= 0 && age < effectiveTTL {
				snap := cloneCompanionsSnapshot(p.companionsCache)
				p.mu.Unlock()
				return snap
			}
		}
		p.mu.Unlock()
	}

	baseURL, err := validateLoopbackBaseURL(cfg.ManagementBaseURL)
	if err != nil {
		return defaultCompanionsSnapshot(cfg.ManagementBaseURL, err.Error())
	}

	if probe == nil {
		hasAuth := reqHeaders != nil && (strings.TrimSpace(reqHeaders.Get("Authorization")) != "" || strings.TrimSpace(reqHeaders.Get("X-Management-Key")) != "")
		if !hasAuth {
			return defaultCompanionsSnapshot(baseURL, "no management auth header on request; skipping loopback probe")
		}
		probe = defaultLoopbackProbe
	}

	authOnly := http.Header{}
	if reqHeaders != nil {
		if v := strings.TrimSpace(reqHeaders.Get("Authorization")); v != "" {
			authOnly.Set("Authorization", v)
		}
		if v := strings.TrimSpace(reqHeaders.Get("X-Management-Key")); v != "" {
			authOnly.Set("X-Management-Key", v)
		}
	}

	snap := companionsSnapshot{BaseURL: baseURL}
	checkedAt := now.UTC().Format(time.RFC3339)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), companionProbeTimeout)
		defer cancel()
		snap.LLMCouncil = probeLLMCouncil(ctx, probe, baseURL+llmCouncilEffectivePath, authOnly, checkedAt)
	}()
	go func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), companionProbeTimeout)
		defer cancel()
		snap.SmartAutoRouter = probeSmartAutoRouter(ctx, probe, baseURL+smartAutoRouterEffectivePath, authOnly, checkedAt)
	}()
	wg.Wait()

	if p != nil && cfg.DiscoveryCacheSeconds > 0 {
		p.mu.Lock()
		p.companionsCache = cloneCompanionsSnapshot(snap)
		p.companionsCachedAt = now
		p.hasCompanionsCache = true
		p.mu.Unlock()
	}

	return snap
}

func probeLLMCouncil(ctx context.Context, probe companionProbeFunc, targetURL string, authHeaders http.Header, checkedAt string) companionStatus {
	st := companionStatus{
		PluginID:  "llm-council",
		State:     companionStateUnknown,
		CheckedAt: checkedAt,
	}
	code, body, err := probe(ctx, targetURL, authHeaders)
	if err != nil {
		st.Note = "probe unreachable (check management_base_url if using a custom port)"
		return st
	}
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented {
		st.State = companionStateNotInstalled
		st.Note = fmt.Sprintf("not installed (HTTP %d)", code)
		return st
	}
	if code != http.StatusOK {
		st.Note = fmt.Sprintf("probe returned HTTP %d", code)
		return st
	}

	var payload struct {
		Config struct {
			Enabled  bool `json:"enabled"`
			Profiles []struct {
				ID               string `json:"id"`
				Description      string `json:"description"`
				EnablePeerReview bool   `json:"enable_peer_review"`
			} `json:"profiles"`
			Presets []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				Description string `json:"description"`
				Fast        bool   `json:"fast"`
			} `json:"presets"`
		} `json:"config"`
		Resolved []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"resolved"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		st.Note = "invalid effective-config JSON"
		return st
	}

	st.Enabled = payload.Config.Enabled
	if !payload.Config.Enabled {
		st.State = companionStateDisabled
		st.Note = "installed but disabled"
		return st
	}

	seen := make(map[string]bool)
	addModel := func(m companionModel) {
		m.ID = strings.TrimSpace(m.ID)
		if m.ID == "" {
			return
		}
		key := strings.ToLower(m.ID)
		if seen[key] {
			return
		}
		seen[key] = true
		st.Models = append(st.Models, m.ID)
		st.Profiles = append(st.Profiles, m)
	}

	for _, prof := range payload.Config.Profiles {
		addModel(companionModel{
			ID:          prof.ID,
			Kind:        "profile",
			Description: strings.TrimSpace(prof.Description),
			Fast:        !prof.EnablePeerReview,
		})
	}
	for _, preset := range payload.Config.Presets {
		desc := strings.TrimSpace(preset.Description)
		if desc == "" {
			desc = strings.TrimSpace(preset.Name)
		}
		addModel(companionModel{
			ID:          preset.ID,
			Kind:        "preset",
			Description: desc,
			Fast:        preset.Fast,
		})
	}
	for _, r := range payload.Resolved {
		kind := strings.TrimSpace(r.Kind)
		if kind == "" {
			kind = "profile"
		}
		addModel(companionModel{
			ID:   r.ID,
			Kind: kind,
		})
	}

	st.State = companionStateAvailable
	return st
}

func probeSmartAutoRouter(ctx context.Context, probe companionProbeFunc, targetURL string, authHeaders http.Header, checkedAt string) companionStatus {
	st := companionStatus{
		PluginID:  "smart-auto-router",
		State:     companionStateUnknown,
		CheckedAt: checkedAt,
	}
	code, body, err := probe(ctx, targetURL, authHeaders)
	if err != nil {
		st.Note = "probe unreachable (check management_base_url if using a custom port)"
		return st
	}
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented {
		st.State = companionStateNotInstalled
		st.Note = fmt.Sprintf("not installed (HTTP %d)", code)
		return st
	}
	if code != http.StatusOK {
		st.Note = fmt.Sprintf("probe returned HTTP %d", code)
		return st
	}

	var payload struct {
		Config struct {
			Enabled       bool `json:"enabled"`
			VirtualModels []struct {
				ID          string `json:"id"`
				Description string `json:"description"`
				MinTier     string `json:"min_tier"`
				ForceReview bool   `json:"force_review"`
			} `json:"virtual_models"`
		} `json:"config"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		st.Note = "invalid effective-config JSON"
		return st
	}

	st.Enabled = payload.Config.Enabled
	if !payload.Config.Enabled {
		st.State = companionStateDisabled
		st.Note = "installed but disabled"
		return st
	}

	seen := make(map[string]bool)
	for _, vm := range payload.Config.VirtualModels {
		id := strings.TrimSpace(vm.ID)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if seen[key] {
			continue
		}
		seen[key] = true
		st.Models = append(st.Models, id)
		st.Profiles = append(st.Profiles, companionModel{
			ID:          id,
			Kind:        "virtual_model",
			Description: strings.TrimSpace(vm.Description),
			MinTier:     strings.TrimSpace(vm.MinTier),
			ForceReview: vm.ForceReview,
		})
	}

	st.State = companionStateAvailable
	return st
}

func cloneCompanionsSnapshot(in companionsSnapshot) companionsSnapshot {
	out := in
	out.LLMCouncil.Models = append([]string(nil), in.LLMCouncil.Models...)
	out.LLMCouncil.Profiles = append([]companionModel(nil), in.LLMCouncil.Profiles...)
	out.SmartAutoRouter.Models = append([]string(nil), in.SmartAutoRouter.Models...)
	out.SmartAutoRouter.Profiles = append([]companionModel(nil), in.SmartAutoRouter.Profiles...)
	return out
}

func cloneToolDef(def map[string]any) map[string]any {
	raw, err := json.Marshal(def)
	if err != nil {
		return def
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return def
	}
	return out
}

func (s companionStatus) hasModel(id string) bool {
	for _, m := range s.Models {
		if strings.EqualFold(m, id) {
			return true
		}
	}
	return false
}

func (s companionStatus) presetIDs() []string {
	out := make([]string, 0, len(s.Profiles))
	for _, pr := range s.Profiles {
		if pr.Kind == "preset" {
			out = append(out, pr.ID)
		}
	}
	return out
}

func resolveCouncilModel(cfg mcpConfig, snap companionsSnapshot, mode, preset string) string {
	if preset = strings.TrimSpace(preset); preset != "" {
		return preset
	}
	wantFast := strings.EqualFold(strings.TrimSpace(mode), "fast")
	configured := cfg.CouncilModel
	defaultID := "council"
	if wantFast {
		configured = cfg.CouncilFastModel
		defaultID = "council-fast"
	}
	if snap.LLMCouncil.State != companionStateAvailable {
		return configured
	}
	if snap.LLMCouncil.hasModel(configured) {
		return configured
	}
	// If the user kept the default model name in mcp-bridge but renamed the profile inside llm-council,
	// pick the matching discovered profile automatically.
	if strings.EqualFold(configured, defaultID) {
		for _, pr := range snap.LLMCouncil.Profiles {
			if pr.Kind == "profile" && pr.Fast == wantFast {
				return pr.ID
			}
		}
		if len(snap.LLMCouncil.Models) > 0 {
			return snap.LLMCouncil.Models[0]
		}
	}
	return configured
}

func resolveRouterModel(cfg mcpConfig, snap companionsSnapshot, mode string) string {
	wantMax := strings.EqualFold(strings.TrimSpace(mode), "max")
	wantReview := strings.EqualFold(strings.TrimSpace(mode), "review")
	configured := cfg.SmartRouterModel
	defaultID := "smart-auto"
	if wantMax {
		configured = cfg.SmartMaxModel
		defaultID = "auto-max"
	} else if wantReview {
		configured = cfg.ReviewModel
		defaultID = "auto-review"
	}
	if snap.SmartAutoRouter.State != companionStateAvailable {
		return configured
	}
	if snap.SmartAutoRouter.hasModel(configured) {
		return configured
	}
	if strings.EqualFold(configured, defaultID) {
		for _, vm := range snap.SmartAutoRouter.Profiles {
			if wantReview && vm.ForceReview {
				return vm.ID
			}
			if wantMax && !vm.ForceReview && strings.Contains(strings.ToLower(vm.ID), "max") {
				return vm.ID
			}
		}
		if !wantMax && !wantReview {
			for _, vm := range snap.SmartAutoRouter.Profiles {
				if !vm.ForceReview && !strings.EqualFold(vm.ID, "auto") {
					return vm.ID
				}
			}
		}
		if len(snap.SmartAutoRouter.Models) > 0 {
			return snap.SmartAutoRouter.Models[0]
		}
	}
	return configured
}

func isModelUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"not found",
		"unknown model",
		"no provider",
		"no auth",
		"unsupported model",
		"does not exist",
		"model_not_found",
		"http 404",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func (p *mcpBridgePlugin) activeToolDefinitions(cfg mcpConfig, snap companionsSnapshot) []map[string]any {
	out := make([]map[string]any, 0, len(mcpToolDefinitions))
	customCouncil := !strings.EqualFold(cfg.CouncilModel, "council") || !strings.EqualFold(cfg.CouncilFastModel, "council-fast")
	customRouter := !strings.EqualFold(cfg.SmartRouterModel, "smart-auto") || !strings.EqualFold(cfg.SmartMaxModel, "auto-max")
	customReview := !strings.EqualFold(cfg.ReviewModel, "auto-review")

	for _, base := range mcpToolDefinitions {
		name, _ := base["name"].(string)
		switch name {
		case "ask_council":
			if snap.LLMCouncil.isUnavailable() && !customCouncil {
				continue
			}
			def := cloneToolDef(base)
			if snap.LLMCouncil.State == companionStateAvailable && len(snap.LLMCouncil.Models) > 0 {
				presets := snap.LLMCouncil.presetIDs()
				desc, _ := def["description"].(string)
				if len(presets) > 0 {
					def["description"] = fmt.Sprintf("%s Discovered presets: %s.", desc, strings.Join(presets, ", "))
				} else {
					def["description"] = fmt.Sprintf("%s Active models: %s.", desc, strings.Join(snap.LLMCouncil.Models, ", "))
				}
				if schema, ok := def["inputSchema"].(map[string]any); ok {
					if props, ok := schema["properties"].(map[string]any); ok {
						if presetProp, ok := props["preset"].(map[string]any); ok {
							presetProp["description"] = fmt.Sprintf("Optional council preset or profile model ID (overrides mode). Available: %s.", strings.Join(snap.LLMCouncil.Models, ", "))
							presetProp["enum"] = snap.LLMCouncil.Models
						}
					}
				}
			}
			out = append(out, def)

		case "ask_smart_router":
			if snap.SmartAutoRouter.isUnavailable() && !customRouter {
				continue
			}
			def := cloneToolDef(base)
			if snap.SmartAutoRouter.State == companionStateAvailable && len(snap.SmartAutoRouter.Models) > 0 {
				desc, _ := def["description"].(string)
				def["description"] = fmt.Sprintf("%s Active virtual models: %s.", desc, strings.Join(snap.SmartAutoRouter.Models, ", "))
			}
			out = append(out, def)

		case "cross_review":
			def := cloneToolDef(base)
			if snap.SmartAutoRouter.isUnavailable() && !customReview {
				def["description"] = "Get an adversarial second-family code, git diff, or architecture plan review via CLIProxyAPI. Focuses strictly on real bugs, security flaws, race conditions, and missed edge cases. Note: optional smart-auto-router plugin is not installed, so pass reviewer_model explicitly (or set review_model in mcp-bridge config)."
				if schema, ok := def["inputSchema"].(map[string]any); ok {
					schema["required"] = []string{"subject", "reviewer_model"}
				}
			}
			out = append(out, def)

		default:
			out = append(out, base)
		}
	}
	return out
}
