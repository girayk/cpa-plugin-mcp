package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type fakeMCPHost struct {
	catalog []catalogModel
	calls   []pluginapi.HostModelExecutionRequest
}

func (f *fakeMCPHost) Catalog() ([]catalogModel, error) { return f.catalog, nil }
func (f *fakeMCPHost) Log(_, _ string, _ map[string]any) {}

func (f *fakeMCPHost) Execute(req pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
	f.calls = append(f.calls, req)
	if req.Model == "fail-model" {
		return pluginapi.HostModelExecutionResponse{StatusCode: 502, Body: []byte(`{"error":"bad gateway"}`)}, nil
	}
	b, _ := json.Marshal(map[string]any{
		"model":   req.Model,
		"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": "answer from " + req.Model}}},
	})
	return pluginapi.HostModelExecutionResponse{
		StatusCode: 200,
		Headers:    http.Header{"X-Router-Model": []string{req.Model}},
		Body:       b,
	}, nil
}

func TestStreamableHTTPMCP(t *testing.T) {
	p, _, err := newMCPBridgePlugin([]byte("enabled: true\n"), nil)
	if err != nil {
		t.Fatalf("newMCPBridgePlugin: %v", err)
	}
	h := &fakeMCPHost{
		catalog: []catalogModel{
			{Provider: "llm-council", Model: "council"},
			{Provider: "smart-auto-router", Model: "smart-auto"},
			{Provider: "antigravity", Model: "gemini-4-neon-high"},
		},
	}

	// 1. initialize returns 200 + Mcp-Session-Id
	initResp := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`),
	})
	if initResp.StatusCode != 200 || initResp.Headers.Get("Mcp-Session-Id") == "" {
		t.Fatalf("unexpected initialize response: %d headers=%v", initResp.StatusCode, initResp.Headers)
	}
	sid := initResp.Headers.Get("Mcp-Session-Id")

	// 2. notification returns 202 Accepted
	notifResp := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`),
	})
	if notifResp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", notifResp.StatusCode)
	}

	// 3. GET returns 405 per Streamable HTTP spec
	getResp := handleManagementRequest(p, h, pluginapi.ManagementRequest{Method: http.MethodGet, Path: mcpEndpointPath})
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /mcp, got %d", getResp.StatusCode)
	}

	// 4. tools/list returns 5 tools
	listResp := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`),
	})
	if listResp.StatusCode != 200 || !strings.Contains(string(listResp.Body), "ask_council") {
		t.Fatalf("unexpected tools/list: %s", string(listResp.Body))
	}

	// 5. tools/call list_models
	callList := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_models","arguments":{"filter":"gemini"}}}`),
	})
	if callList.StatusCode != 200 || !strings.Contains(string(callList.Body), "gemini-4-neon-high") {
		t.Fatalf("unexpected list_models call: %s", string(callList.Body))
	}

	// 6. tools/call ask_council
	callCouncil := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ask_council","arguments":{"prompt":"Kafka vs Redis","mode":"fast"}}}`),
	})
	if callCouncil.StatusCode != 200 || !strings.Contains(string(callCouncil.Body), "answer from council-fast") {
		t.Fatalf("unexpected ask_council call: %s", string(callCouncil.Body))
	}

	// 7. tools/call error sets isError:true
	callErr := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ask_model","arguments":{"model":"fail-model","prompt":"hi"}}}`),
	})
	if callErr.StatusCode != 200 || !strings.Contains(string(callErr.Body), `"isError":true`) {
		t.Fatalf("expected isError:true for failed model, got: %s", string(callErr.Body))
	}

	// 8. DELETE closes session
	delResp := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method:  http.MethodDelete,
		Path:    mcpEndpointPath,
		Headers: http.Header{"Mcp-Session-Id": []string{sid}},
	})
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 on DELETE, got %d", delResp.StatusCode)
	}
}
