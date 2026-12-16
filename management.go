package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

//go:embed dashboard.html
var mcpDashboardHTML []byte

type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes,omitempty"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

type managementRoute struct {
	Method      string `json:"Method"`
	Path        string `json:"Path"`
	Description string `json:"Description,omitempty"`
}

type resourceRoute struct {
	Path        string `json:"Path"`
	Menu        string `json:"Menu"`
	Description string `json:"Description"`
}

func mcpManagementRegistration() managementRegistrationResponse {
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: http.MethodPost, Path: "/mcp", Description: "Native Streamable HTTP MCP JSON-RPC 2.0 endpoint (/v0/management/mcp)."},
			{Method: http.MethodGet, Path: "/mcp", Description: "MCP Streamable HTTP GET handler (returns 405 per spec)."},
			{Method: http.MethodDelete, Path: "/mcp", Description: "MCP Streamable HTTP session termination handler."},
			{Method: http.MethodGet, Path: "/plugins/" + pluginID + "/status", Description: "Read MCP Bridge config, live call count, and recent tool calls."},
		},
		Resources: []resourceRoute{
			{
				Path:        "/config",
				Menu:        "MCP Bridge",
				Description: "Connect Claude Code and MCP clients natively over Streamable HTTP (/v0/management/mcp).",
			},
		},
	}
}

func handleManagementRequest(p *mcpBridgePlugin, host modelHost, req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	path := strings.TrimRight(strings.TrimSpace(req.Path), "/")

	if path == mcpEndpointPath {
		if p == nil {
			return jsonMgmtResponse(http.StatusServiceUnavailable, map[string]any{"error": "mcp-bridge is not initialized"})
		}
		return p.handleMCPHTTP(host, req)
	}

	if path == mgmtDashboardPath {
		return pluginapi.ManagementResponse{
			StatusCode: http.StatusOK,
			Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       mcpDashboardHTML,
		}
	}

	if path == mgmtBasePath+"/status" {
		if p == nil {
			return jsonMgmtResponse(http.StatusOK, map[string]any{"config": defaultMCPConfig(), "calls": []any{}})
		}
		p.mu.Lock()
		cfg := p.config
		calls := append([]mcpCallRecord(nil), p.calls...)
		sessions := len(p.sessions)
		p.mu.Unlock()
		return jsonMgmtResponse(http.StatusOK, map[string]any{
			"endpoint":        mcpEndpointPath,
			"config":          cfg,
			"active_sessions": sessions,
			"calls":           calls,
		})
	}

	return jsonMgmtResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path})
}

func jsonMgmtResponse(status int, payload any) pluginapi.ManagementResponse {
	b, _ := json.Marshal(payload)
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json"}},
		Body:       b,
	}
}
