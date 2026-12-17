package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestValidateLoopbackBaseURL(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"", "http://127.0.0.1:8317"},
		{"http://127.0.0.1:8317/", "http://127.0.0.1:8317"},
		{"http://localhost:9000", "http://localhost:9000"},
		{"https://localhost:8417", "https://localhost:8417"},
		{"http://[::1]:8317", "http://[::1]:8317"},
	}
	for _, tc := range valid {
		got, err := validateLoopbackBaseURL(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("validateLoopbackBaseURL(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	invalid := []string{
		"https://evil.example.com",
		"http://192.168.1.10:8317",
		"http://169.254.169.254",
		"ftp://127.0.0.1:8317",
		"http://user:pass@127.0.0.1:8317",
		"http://127.0.0.1:8317?foo=bar",
		"http://127.0.0.1:8317#frag",
		"not-a-url",
	}
	for _, in := range invalid {
		if got, err := validateLoopbackBaseURL(in); err == nil {
			t.Errorf("validateLoopbackBaseURL(%q) = %q, expected error", in, got)
		}
	}
}

func TestCompanionDiscoveryAvailableAndPresets(t *testing.T) {
	p, _, err := newMCPBridgePlugin(nil, nil)
	if err != nil {
		t.Fatalf("newMCPBridgePlugin: %v", err)
	}
	p.probeHTTP = func(_ context.Context, rawURL string, auth http.Header) (int, []byte, error) {
		if auth.Get("Authorization") != "Bearer test-key" {
			t.Errorf("expected Authorization header forwarded to loopback, got %q", auth.Get("Authorization"))
		}
		if strings.HasSuffix(rawURL, llmCouncilEffectivePath) {
			return http.StatusOK, []byte(`{
				"config": {
					"enabled": true,
					"profiles": [
						{"id": "my-council", "description": "Primary 3-stage", "enable_peer_review": true},
						{"id": "council-fast", "description": "Fast 2-stage", "enable_peer_review": false}
					],
					"presets": [
						{"id": "council-review", "name": "Code Review", "fast": false},
						{"id": "council-security", "name": "Security Audit", "fast": false}
					]
				}
			}`), nil
		}
		if strings.HasSuffix(rawURL, smartAutoRouterEffectivePath) {
			return http.StatusOK, []byte(`{
				"config": {
					"enabled": true,
					"virtual_models": [
						{"id": "smart-auto", "description": "Auto"},
						{"id": "auto-max", "description": "Max", "min_tier": "high"},
						{"id": "my-review", "description": "Review", "force_review": true}
					]
				}
			}`), nil
		}
		return http.StatusNotFound, nil, nil
	}

	host := &fakeMCPHost{
		catalog: []catalogModel{{Provider: "gemini", Model: "model-a"}},
	}
	hdrs := http.Header{"Authorization": []string{"Bearer test-key"}}

	// 1. tools/list returns all 11 tools and populates ask_council preset enum dynamically.
	listResp := handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    mcpEndpointPath,
		Headers: hdrs,
		Body:    []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
	})
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("tools/list status = %d: %s", listResp.StatusCode, listResp.Body)
	}
	var listParsed struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listResp.Body, &listParsed); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(listParsed.Result.Tools) != len(mcpToolDefinitions) {
		t.Fatalf("got %d tools, want %d", len(listParsed.Result.Tools), len(mcpToolDefinitions))
	}
	var councilTool map[string]any
	for _, td := range listParsed.Result.Tools {
		if td["name"] == "ask_council" {
			councilTool = td
		}
	}
	if councilTool == nil {
		t.Fatal("ask_council missing from tools/list")
	}
	props := councilTool["inputSchema"].(map[string]any)["properties"].(map[string]any)
	enumRaw := props["preset"].(map[string]any)["enum"].([]any)
	if len(enumRaw) != 4 {
		t.Fatalf("expected 4 discovered council models in preset enum, got %v", enumRaw)
	}

	// 2. list_models appends discovered companion virtual models.
	lmResp := handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    mcpEndpointPath,
		Headers: hdrs,
		Body:    []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_models","arguments":{}}}`),
	})
	bodyStr := string(lmResp.Body)
	for _, want := range []string{"model-a (gemini)", "my-council (plugin/llm-council)", "council-security (plugin/llm-council)", "my-review (plugin/smart-auto-router)"} {
		if !strings.Contains(bodyStr, want) {
			t.Errorf("list_models missing %q in %s", want, bodyStr)
		}
	}

	// 3. ask_council without preset resolves renamed default profile "my-council".
	_ = handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    mcpEndpointPath,
		Headers: hdrs,
		Body:    []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ask_council","arguments":{"prompt":"hi"}}}`),
	})
	// 4. ask_council with explicit preset routes to "council-security".
	_ = handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    mcpEndpointPath,
		Headers: hdrs,
		Body:    []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ask_council","arguments":{"prompt":"hi","preset":"council-security"}}}`),
	})
	// 5. cross_review without reviewer_model resolves renamed review model "my-review".
	_ = handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    mcpEndpointPath,
		Headers: hdrs,
		Body:    []byte(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"cross_review","arguments":{"subject":"diff"}}}`),
	})
	if len(host.calls) != 3 {
		t.Fatalf("expected 3 execute calls, got %d", len(host.calls))
	}
	if host.calls[0].Model != "my-council" || host.calls[1].Model != "council-security" || host.calls[2].Model != "my-review" {
		t.Fatalf("unexpected routed models: %q, %q, %q", host.calls[0].Model, host.calls[1].Model, host.calls[2].Model)
	}
}

func TestCompanionDiscoveryMissingHidesOptionalTools(t *testing.T) {
	p, _, err := newMCPBridgePlugin(nil, nil)
	if err != nil {
		t.Fatalf("newMCPBridgePlugin: %v", err)
	}
	p.probeHTTP = func(_ context.Context, rawURL string, _ http.Header) (int, []byte, error) {
		if strings.HasSuffix(rawURL, llmCouncilEffectivePath) {
			return http.StatusNotFound, []byte(`{"error":"not found"}`), nil
		}
		return http.StatusOK, []byte(`{"config":{"enabled":false}}`), nil
	}

	host := &fakeMCPHost{}
	hdrs := http.Header{"Authorization": []string{"Bearer k"}}

	listResp := handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    mcpEndpointPath,
		Headers: hdrs,
		Body:    []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
	})
	var listParsed struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listResp.Body, &listParsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(listParsed.Result.Tools) != len(mcpToolDefinitions)-2 {
		t.Fatalf("expected %d active tools when companions missing/disabled, got %d", len(mcpToolDefinitions)-2, len(listParsed.Result.Tools))
	}
	var reviewReq []any
	for _, td := range listParsed.Result.Tools {
		if td["name"] == "ask_council" || td["name"] == "ask_smart_router" {
			t.Errorf("optional tool %s should be hidden", td["name"])
		}
		if td["name"] == "cross_review" {
			reviewReq = td["inputSchema"].(map[string]any)["required"].([]any)
		}
	}
	if len(reviewReq) != 2 {
		t.Fatalf("cross_review should require [subject, reviewer_model] when router disabled, got %v", reviewReq)
	}

	// Direct calls return helpful errors without executing host.Execute.
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"ask_council", `{"prompt":"x"}`, "optional 'llm-council' plugin"},
		{"ask_smart_router", `{"prompt":"x"}`, "optional 'smart-auto-router' plugin"},
		{"cross_review", `{"subject":"x"}`, "Pass 'reviewer_model' explicitly"},
	} {
		resp := handleManagementRequest(p, host, pluginapi.ManagementRequest{
			Method:  http.MethodPost,
			Path:    mcpEndpointPath,
			Headers: hdrs,
			Body:    []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + tc.name + `","arguments":` + tc.args + `}}`),
		})
		if !strings.Contains(string(resp.Body), tc.want) {
			t.Errorf("%s error = %s, want substring %q", tc.name, resp.Body, tc.want)
		}
	}
	if len(host.calls) != 0 {
		t.Fatalf("expected 0 host.Execute calls for unavailable companions, got %d", len(host.calls))
	}

	// Explicit reviewer_model still works!
	okResp := handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method:  http.MethodPost,
		Path:    mcpEndpointPath,
		Headers: hdrs,
		Body:    []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"cross_review","arguments":{"subject":"x","reviewer_model":"direct-model"}}}`),
	})
	if !strings.Contains(string(okResp.Body), "answer from direct-model") {
		t.Fatalf("cross_review with explicit reviewer_model failed: %s", okResp.Body)
	}
}

func TestCompanionDiscoveryFailOpenAndCustomOverride(t *testing.T) {
	// 1. Unreachable probe keeps tools visible (fail-open for custom ports) and wraps model-not-found errors.
	p, _, err := newMCPBridgePlugin(nil, nil)
	if err != nil {
		t.Fatalf("newMCPBridgePlugin: %v", err)
	}
	p.probeHTTP = func(_ context.Context, _ string, _ http.Header) (int, []byte, error) {
		return 0, nil, errors.New("connection refused")
	}
	host := &fakeMCPHost{
		execFn: func(req pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
			return pluginapi.HostModelExecutionResponse{StatusCode: 404, Body: []byte(`{"error":"model_not_found"}`)}, nil
		},
	}
	listResp := handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`),
	})
	if !strings.Contains(string(listResp.Body), `"ask_council"`) || !strings.Contains(string(listResp.Body), `"ask_smart_router"`) {
		t.Fatalf("expected fail-open tools when probe unreachable: %s", listResp.Body)
	}
	callResp := handleManagementRequest(p, host, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask_council","arguments":{"prompt":"hi"}}}`),
	})
	if !strings.Contains(string(callResp.Body), "parallel_compare") {
		t.Fatalf("expected wrapped helpful error, got %s", callResp.Body)
	}

	// 2. Custom council_model keeps ask_council visible even when llm-council returns 404.
	p2, _, err := newMCPBridgePlugin([]byte("council_model: my-custom-council\n"), nil)
	if err != nil {
		t.Fatalf("newMCPBridgePlugin custom: %v", err)
	}
	p2.probeHTTP = func(_ context.Context, _ string, _ http.Header) (int, []byte, error) {
		return http.StatusNotFound, nil, nil
	}
	snap := p2.discoverCompanions(nil, true)
	defs := p2.activeToolDefinitions(p2.config, snap)
	foundCouncil, foundRouter := false, false
	for _, d := range defs {
		if d["name"] == "ask_council" {
			foundCouncil = true
		}
		if d["name"] == "ask_smart_router" {
			foundRouter = true
		}
	}
	if !foundCouncil || foundRouter {
		t.Fatalf("expected ask_council=true (custom override), ask_smart_router=false; got %v, %v", foundCouncil, foundRouter)
	}
}

func TestCompanionDiscoveryCacheAndStatusRefresh(t *testing.T) {
	p, _, err := newMCPBridgePlugin([]byte("discovery_cache_seconds: 30\n"), nil)
	if err != nil {
		t.Fatalf("newMCPBridgePlugin: %v", err)
	}
	cur := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return cur }

	var calls atomic.Int32
	p.probeHTTP = func(_ context.Context, _ string, _ http.Header) (int, []byte, error) {
		calls.Add(1)
		return http.StatusOK, []byte(`{"config":{"enabled":true}}`), nil
	}

	_ = p.discoverCompanions(nil, false)
	if got := calls.Load(); got != 2 {
		t.Fatalf("first discover probe calls = %d, want 2", got)
	}
	// Within TTL -> cached (0 new probes).
	cur = cur.Add(10 * time.Second)
	_ = p.discoverCompanions(nil, false)
	if got := calls.Load(); got != 2 {
		t.Fatalf("cached discover probe calls = %d, want 2", got)
	}
	// /status?refresh=1 -> bypasses cache (+2 probes).
	stResp := handleManagementRequest(p, &fakeMCPHost{}, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   mgmtBasePath + "/status",
		Query:  map[string][]string{"refresh": {"1"}},
	})
	if stResp.StatusCode != http.StatusOK || calls.Load() != 4 {
		t.Fatalf("status refresh failed: status=%d calls=%d body=%s", stResp.StatusCode, calls.Load(), stResp.Body)
	}
	// Past TTL -> re-probes (+2 probes).
	cur = cur.Add(31 * time.Second)
	_ = p.discoverCompanions(nil, false)
	if got := calls.Load(); got != 6 {
		t.Fatalf("expired cache probe calls = %d, want 6", got)
	}
}
