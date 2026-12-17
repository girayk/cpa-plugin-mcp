package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

//go:embed dashboard.html
var mcpDashboardHTML []byte

//go:embed logo.png
var mcpLogoPNG []byte

const mgmtLogoPath = "/v0/resource/plugins/" + pluginID + "/logo.png"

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
	Menu        string `json:"Menu,omitempty"`
	Description string `json:"Description,omitempty"`
}

func mcpManagementRegistration() managementRegistrationResponse {
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{Method: http.MethodPost, Path: "/mcp", Description: "Native Streamable HTTP MCP JSON-RPC 2.0 endpoint (/v0/management/mcp)."},
			{Method: http.MethodGet, Path: "/mcp", Description: "MCP Streamable HTTP GET handler (returns 405 per spec)."},
			{Method: http.MethodDelete, Path: "/mcp", Description: "MCP Streamable HTTP session termination handler."},
			{Method: http.MethodGet, Path: "/plugins/" + pluginID + "/status", Description: "Read MCP Bridge config, live call count, and recent tool calls."},
			{Method: http.MethodGet, Path: "/plugins/" + pluginID + "/handoffs", Description: "List saved session handoffs or fetch one by ?id= (supports ?id=latest, ?tag=, ?source=, ?limit=)."},
			{Method: http.MethodPost, Path: "/plugins/" + pluginID + "/handoffs", Description: "Create or update a saved session handoff."},
			{Method: http.MethodDelete, Path: "/plugins/" + pluginID + "/handoffs", Description: "Delete a saved session handoff by ?id= or JSON body (id or clear_all)."},
		},
		Resources: []resourceRoute{
			{
				Path:        "/config",
				Menu:        "MCP Bridge",
				Description: "Connect Claude Code and MCP clients natively over Streamable HTTP (/v0/management/mcp).",
			},
			{
				Path: "/logo.png",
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

	if path == mgmtLogoPath {
		return pluginapi.ManagementResponse{
			StatusCode: http.StatusOK,
			Headers: http.Header{
				"Content-Type":  []string{"image/png"},
				"Cache-Control": []string{"public, max-age=86400"},
			},
			Body: mcpLogoPNG,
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
		handoffCount := 0
		handoffNote := ""
		if p.handoffs != nil {
			handoffCount = p.handoffs.Count()
			handoffNote = p.handoffs.Note()
		}
		forceRefresh := req.Query != nil && (req.Query.Get("refresh") == "1" || strings.EqualFold(req.Query.Get("refresh"), "true"))
		companions := p.discoverCompanions(req.Headers, forceRefresh)
		activeDefs := p.activeToolDefinitions(cfg, companions)
		activeNames := make([]string, 0, len(activeDefs))
		for _, d := range activeDefs {
			if n, ok := d["name"].(string); ok {
				activeNames = append(activeNames, n)
			}
		}
		resp := map[string]any{
			"endpoint":         mcpEndpointPath,
			"config":           cfg,
			"active_sessions":  sessions,
			"calls":            calls,
			"tool_count":       len(activeNames),
			"total_tool_count": len(mcpToolDefinitions),
			"active_tools":     activeNames,
			"companions":       companions,
			"handoff_count":    handoffCount,
		}
		if handoffNote != "" {
			resp["handoff_note"] = handoffNote
		}
		return jsonMgmtResponse(http.StatusOK, resp)
	}

	if path == mgmtBasePath+"/handoffs" {
		if p == nil || p.handoffs == nil {
			return jsonMgmtResponse(http.StatusServiceUnavailable, map[string]any{"error": "handoff store is unavailable"})
		}
		return p.handleHandoffsHTTP(req)
	}

	return jsonMgmtResponse(http.StatusNotFound, map[string]any{"error": "not found: " + path})
}

func (p *mcpBridgePlugin) handleHandoffsHTTP(req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	switch method {
	case http.MethodGet:
		id := strings.TrimSpace(req.Query.Get("id"))
		tag := strings.TrimSpace(req.Query.Get("tag"))
		source := strings.TrimSpace(req.Query.Get("source"))
		if id != "" {
			rec, ok := p.handoffs.Get(id, tag, source)
			if !ok {
				return jsonMgmtResponse(http.StatusNotFound, map[string]any{"error": "handoff not found"})
			}
			return jsonMgmtResponse(http.StatusOK, handoffGetResponse{
				handoffRecord: rec,
				Markdown:      formatHandoffMarkdown(rec),
			})
		}
		limit := defaultHandoffListLimit
		if rawLimit := strings.TrimSpace(req.Query.Get("limit")); rawLimit != "" {
			if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
				limit = parsed
			}
		}
		items := p.handoffs.List(tag, source, limit)
		payload := map[string]any{
			"count":        len(items),
			"handoffs":     items,
			"store_path":   p.handoffs.Path(),
			"max_handoffs": p.handoffs.MaxItems(),
		}
		if note := p.handoffs.Note(); note != "" {
			payload["note"] = note
		}
		return jsonMgmtResponse(http.StatusOK, payload)

	case http.MethodPost:
		var in handoffInput
		if err := json.Unmarshal(req.Body, &in); err != nil {
			return jsonMgmtResponse(http.StatusBadRequest, map[string]any{"error": "invalid JSON body: " + err.Error()})
		}
		rec, created, err := p.handoffs.Save(in)
		if err != nil {
			if errors.Is(err, errHandoffValidation) {
				return jsonMgmtResponse(http.StatusBadRequest, map[string]any{"error": err.Error()})
			}
			return jsonMgmtResponse(http.StatusInternalServerError, map[string]any{"error": err.Error()})
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		return jsonMgmtResponse(status, handoffGetResponse{
			handoffRecord: rec,
			Markdown:      formatHandoffMarkdown(rec),
		})

	case http.MethodDelete:
		id := strings.TrimSpace(req.Query.Get("id"))
		clearAll := false
		if len(strings.TrimSpace(string(req.Body))) > 0 {
			var body struct {
				ID       string `json:"id"`
				ClearAll bool   `json:"clear_all"`
			}
			if err := json.Unmarshal(req.Body, &body); err != nil {
				return jsonMgmtResponse(http.StatusBadRequest, map[string]any{"error": "invalid JSON body: " + err.Error()})
			}
			if id == "" {
				id = strings.TrimSpace(body.ID)
			}
			clearAll = body.ClearAll
		}
		if !clearAll && id == "" {
			return jsonMgmtResponse(http.StatusBadRequest, map[string]any{"error": "must specify id or clear_all"})
		}
		if clearAll {
			deleted, err := p.handoffs.ClearAll()
			if err != nil {
				return jsonMgmtResponse(http.StatusInternalServerError, map[string]any{"error": err.Error()})
			}
			return jsonMgmtResponse(http.StatusOK, map[string]any{"deleted": deleted, "clear_all": true})
		}
		deleted, err := p.handoffs.Delete(id)
		if err != nil {
			return jsonMgmtResponse(http.StatusInternalServerError, map[string]any{"error": err.Error()})
		}
		if !deleted {
			return jsonMgmtResponse(http.StatusNotFound, map[string]any{"error": "handoff not found"})
		}
		return jsonMgmtResponse(http.StatusOK, map[string]any{"deleted": 1, "id": id})

	default:
		return pluginapi.ManagementResponse{
			StatusCode: http.StatusMethodNotAllowed,
			Headers:    http.Header{"Allow": []string{"GET, POST, DELETE"}, "Content-Type": []string{"application/json"}},
			Body:       []byte(`{"error":"method not allowed"}`),
		}
	}
}

func jsonMgmtResponse(status int, payload any) pluginapi.ManagementResponse {
	b, _ := json.Marshal(payload)
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json"}},
		Body:       b,
	}
}
