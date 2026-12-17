package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	mcpEndpointPath   = "/v0/management/mcp"
	mgmtBasePath      = "/v0/management/plugins/" + pluginID
	mgmtDashboardPath = "/v0/resource/plugins/" + pluginID + "/config"
	maxStoredCalls    = 100
)

var supportedProtocolVersions = map[string]bool{
	"2025-06-18": true,
	"2025-03-26": true,
	"2024-11-05": true,
	"2024-10-07": true,
}

type catalogModel struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type mcpCallRecord struct {
	Timestamp int64  `json:"ts"`
	Tool      string `json:"tool"`
	Model     string `json:"model,omitempty"`
	LatencyMs int64  `json:"latency_ms"`
	OK        bool   `json:"ok"`
	Preview   string `json:"preview"`
}

type modelHost interface {
	Execute(pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error)
	Catalog() ([]catalogModel, error)
	Log(level, message string, fields map[string]any)
}

type mcpBridgePlugin struct {
	mu                 sync.Mutex
	config             mcpConfig
	sessions           map[string]time.Time
	calls              []mcpCallRecord
	handoffs           *handoffStore
	companionsCache    companionsSnapshot
	companionsCachedAt time.Time
	hasCompanionsCache bool
	probeHTTP          companionProbeFunc
	now                func() time.Time
}

func newMCPBridgePlugin(configYAML []byte, prev *mcpBridgePlugin) (*mcpBridgePlugin, pluginapi.Metadata, error) {
	cfg, err := decodeMCPConfig(configYAML)
	if err != nil {
		return nil, pluginapi.Metadata{}, err
	}
	_, defaultNote := defaultHandoffStorePath()
	storeNote := ""
	if cfg.HandoffStorePath == "" {
		storeNote = defaultNote
	}
	var store *handoffStore
	if prev != nil && prev.handoffs != nil && prev.handoffs.Path() == expandUserPath(cfg.HandoffStorePath) {
		store = prev.handoffs
		store.SetMaxItems(cfg.MaxHandoffs)
	} else {
		store, _ = newHandoffStore(cfg.HandoffStorePath, cfg.MaxHandoffs, storeNote)
	}
	p := &mcpBridgePlugin{
		config:   cfg,
		sessions: make(map[string]time.Time),
		calls:    make([]mcpCallRecord, 0, 32),
		handoffs: store,
	}
	if prev != nil {
		prev.mu.Lock()
		for k, v := range prev.sessions {
			p.sessions[k] = v
		}
		p.calls = append(p.calls, prev.calls...)
		prev.mu.Unlock()
	}

	meta := pluginapi.Metadata{
		Name:             pluginName,
		Version:          pluginVersion,
		Author:           "girayk",
		GitHubRepository: pluginRepo,
		Logo:             mgmtLogoPath,
		ConfigFields: []pluginapi.ConfigField{
			{Name: "enabled", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Enable the native Streamable HTTP MCP endpoint (/v0/management/mcp)."},
			{Name: "council_model", Type: pluginapi.ConfigFieldTypeString, Description: "Model ID called by ask_council (mode=full)."},
			{Name: "council_fast_model", Type: pluginapi.ConfigFieldTypeString, Description: "Model ID called by ask_council (mode=fast)."},
			{Name: "smart_router_model", Type: pluginapi.ConfigFieldTypeString, Description: "Model ID called by ask_smart_router (mode=auto)."},
			{Name: "smart_max_model", Type: pluginapi.ConfigFieldTypeString, Description: "Model ID called by ask_smart_router (mode=max)."},
			{Name: "review_model", Type: pluginapi.ConfigFieldTypeString, Description: "Default reviewer model ID called by cross_review."},
			{Name: "handoff_store_path", Type: pluginapi.ConfigFieldTypeString, Description: "JSON file path used to persist session handoffs (defaults to ~/.cli-proxy-api/plugin-data/mcp-bridge/handoffs.json)."},
			{Name: "max_handoffs", Type: pluginapi.ConfigFieldTypeInteger, Description: "Maximum number of handoff records retained before pruning the oldest (default 50)."},
			{Name: "management_base_url", Type: pluginapi.ConfigFieldTypeString, Description: "Loopback CLIProxyAPI base URL used to auto-discover optional companion plugins via effective-config (default http://127.0.0.1:8317; loopback only)."},
			{Name: "discovery_cache_seconds", Type: pluginapi.ConfigFieldTypeInteger, Description: "Cache TTL in seconds for companion plugin discovery (default 30; 0 disables caching)."},
		},
	}
	return p, meta, nil
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var mcpToolDefinitions = []map[string]any{
	{
		"name":        "list_models",
		"description": "List all live models currently available in CLIProxyAPI (including plugin virtual models such as council, council-fast, smart-auto, auto-max, and auto-review).",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"filter": map[string]any{
					"type":        "string",
					"description": "Optional case-insensitive substring filter (e.g. 'gemini', 'gpt', 'claude', 'council', 'auto').",
				},
			},
			"additionalProperties": false,
		},
	},
	{
		"name":        "ask_council",
		"description": "Consult the multi-model LLM Council inside CLIProxyAPI (requires optional llm-council plugin or a custom council_model). Runs parallel opinions across multiple model families, performs anonymous peer review and ranking (in full mode), and returns the Chairman's synthesized answer.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt":  map[string]any{"type": "string", "description": "The question, architectural decision, or problem to deliberate on."},
				"context": map[string]any{"type": "string", "description": "Optional supporting context (code snippets, design notes, stack traces)."},
				"mode":    map[string]any{"type": "string", "enum": []string{"full", "fast"}, "description": "'full' runs 3-stage council; 'fast' runs 2-stage council-fast. Defaults to 'full'."},
				"preset":  map[string]any{"type": "string", "description": "Optional council preset or profile model ID (overrides mode, e.g. council-review, council-arch, council-quick)."},
			},
			"required":             []string{"prompt"},
			"additionalProperties": false,
		},
	},
	{
		"name":        "cross_review",
		"description": "Get an adversarial second-family code, git diff, or architecture plan review via CLIProxyAPI (defaults to auto-review when optional smart-auto-router plugin is installed, or any explicit reviewer_model). Focuses strictly on real bugs, security flaws, race conditions, and missed edge cases.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"subject":        map[string]any{"type": "string", "description": "The code, git diff, or architectural plan to review."},
				"focus":          map[string]any{"type": "string", "description": "Optional specific review focus (e.g. 'auth security', 'race conditions')."},
				"reviewer_model": map[string]any{"type": "string", "description": "Optional explicit reviewer model ID from CLIProxyAPI (defaults to auto-review)."},
			},
			"required":             []string{"subject"},
			"additionalProperties": false,
		},
	},
	{
		"name":        "ask_smart_router",
		"description": "Send a prompt through CLIProxyAPI's Smart Auto Router (requires optional smart-auto-router plugin or a custom smart_router_model), dynamically picking model family and reasoning tier with automatic fallback.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt":     map[string]any{"type": "string", "description": "The prompt to route."},
				"context":    map[string]any{"type": "string", "description": "Optional additional context."},
				"mode":       map[string]any{"type": "string", "enum": []string{"auto", "max"}, "description": "'auto' uses smart-auto; 'max' uses auto-max. Defaults to 'auto'."},
				"override":   map[string]any{"type": "string", "description": "Optional leading override tags (e.g. '@neon @xhigh', '@codex', '@review')."},
				"session_id": map[string]any{"type": "string", "description": "Optional session identifier to preserve router stickiness across turns."},
			},
			"required":             []string{"prompt"},
			"additionalProperties": false,
		},
	},
	{
		"name":        "ask_model",
		"description": "Query any specific model registered in CLIProxyAPI directly. Call list_models first to inspect exact available model IDs.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"model":         map[string]any{"type": "string", "description": "Exact model ID from CLIProxyAPI."},
				"prompt":        map[string]any{"type": "string", "description": "User prompt to send to the model."},
				"system_prompt": map[string]any{"type": "string", "description": "Optional system prompt."},
				"context":       map[string]any{"type": "string", "description": "Optional supporting context."},
				"temperature":   map[string]any{"type": "number", "description": "Optional sampling temperature."},
				"max_tokens":    map[string]any{"type": "integer", "description": "Optional maximum output tokens."},
			},
			"required":             []string{"model", "prompt"},
			"additionalProperties": false,
		},
	},
	{
		"name":        "ask_with_fallback",
		"description": "Send a prompt to an ordered list of CLIProxyAPI model IDs (primary to fallback) and return the first successful response with per-attempt diagnostics.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt":          map[string]any{"type": "string", "description": "User prompt to send to the models."},
				"models":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "description": "Ordered list of model IDs to try from primary to fallback."},
				"system":          map[string]any{"type": "string", "description": "Optional system prompt."},
				"temperature":     map[string]any{"type": "number", "description": "Optional sampling temperature."},
				"max_tokens":      map[string]any{"type": "integer", "description": "Optional maximum output tokens."},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "Optional per-call timeout in seconds (defaults to 60; 0 disables the extra per-call timeout)."},
			},
			"required":             []string{"prompt", "models"},
			"additionalProperties": false,
		},
	},
	{
		"name":        "parallel_compare",
		"description": "Query 2 to 6 CLIProxyAPI models concurrently with the same prompt and return raw JSON with per-model responses, timings, pairwise TF cosine similarity, and an optional bounded line diff.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompt":          map[string]any{"type": "string", "description": "User prompt to send to all models."},
				"models":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 2, "maxItems": 6, "description": "List of 2 to 6 model IDs to query concurrently."},
				"system":          map[string]any{"type": "string", "description": "Optional system prompt."},
				"temperature":     map[string]any{"type": "number", "description": "Optional sampling temperature."},
				"max_tokens":      map[string]any{"type": "integer", "description": "Optional maximum output tokens."},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "Optional per-call timeout in seconds (defaults to 60; 0 disables the extra per-call timeout)."},
				"include_diff":    map[string]any{"type": "boolean", "description": "Include a compact line diff comparing the first two successful models (defaults to true)."},
			},
			"required":             []string{"prompt", "models"},
			"additionalProperties": false,
		},
	},
	{
		"name":        "handoff_save",
		"description": "Create or update a structured session handoff record persisted on disk for transferring context between clients (for example PI-Desktop and Claude Code).",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":         map[string]any{"type": "string", "description": "Optional unique identifier to update an existing handoff or set a custom ID (sanitized to [a-zA-Z0-9._-])."},
				"title":      map[string]any{"type": "string", "description": "Short descriptive title for the handoff."},
				"summary":    map[string]any{"type": "string", "description": "Main conversation or task summary."},
				"source":     map[string]any{"type": "string", "description": "Optional source client name (e.g. 'pi-desktop', 'claude-code', 'webui')."},
				"target":     map[string]any{"type": "string", "description": "Optional intended target client name."},
				"decisions":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of key decisions made."},
				"next_steps": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of follow-up actions."},
				"files":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of relevant file paths."},
				"tags":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional tags for filtering."},
				"context":    map[string]any{"type": "string", "description": "Optional extra notes or snippets (capped cleanly at 64 KB)."},
			},
			"required":             []string{"title", "summary"},
			"additionalProperties": false,
		},
	},
	{
		"name":        "handoff_get",
		"description": "Fetch a saved handoff by ID (or 'latest', optionally filtered by tag or source), returning the full record and a copy-ready Markdown summary.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":     map[string]any{"type": "string", "description": "Handoff ID or 'latest' (defaults to 'latest')."},
				"tag":    map[string]any{"type": "string", "description": "Optional case-insensitive tag filter."},
				"source": map[string]any{"type": "string", "description": "Optional case-insensitive source filter."},
			},
			"additionalProperties": false,
		},
	},
	{
		"name":        "handoff_list",
		"description": "List saved session handoffs newest-first as compact summaries, with optional tag, source, and limit filters.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tag":    map[string]any{"type": "string", "description": "Optional case-insensitive tag filter."},
				"source": map[string]any{"type": "string", "description": "Optional case-insensitive source filter."},
				"limit":  map[string]any{"type": "integer", "minimum": 1, "description": "Maximum number of handoffs to return (defaults to 20)."},
			},
			"additionalProperties": false,
		},
	},
	{
		"name":        "handoff_delete",
		"description": "Delete a saved handoff by ID, or clear all saved handoffs when clear_all is true.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":        map[string]any{"type": "string", "description": "ID of the handoff to delete."},
				"clear_all": map[string]any{"type": "boolean", "description": "When true, deletes all saved handoffs."},
			},
			"additionalProperties": false,
		},
	},
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (p *mcpBridgePlugin) recordCall(tool, model string, ms int64, ok bool, preview string) {
	if len(preview) > 120 {
		preview = preview[:120]
	}
	p.mu.Lock()
	p.calls = append(p.calls, mcpCallRecord{
		Timestamp: time.Now().UnixMilli(),
		Tool:      tool,
		Model:     model,
		LatencyMs: ms,
		OK:        ok,
		Preview:   preview,
	})
	if len(p.calls) > maxStoredCalls {
		p.calls = p.calls[len(p.calls)-maxStoredCalls:]
	}
	p.mu.Unlock()
}

func (p *mcpBridgePlugin) handleMCPHTTP(host modelHost, req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	p.mu.Lock()
	enabled := p.config.Enabled
	p.mu.Unlock()
	if !enabled {
		return jsonMgmtResponse(http.StatusServiceUnavailable, map[string]any{"error": "mcp-bridge plugin is disabled"})
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	switch method {
	case http.MethodGet:
		// Per MCP Streamable HTTP spec, return 405 when unsolicited server SSE stream on GET is not used.
		return pluginapi.ManagementResponse{
			StatusCode: http.StatusMethodNotAllowed,
			Headers:    http.Header{"Allow": []string{"POST, DELETE"}},
			Body:       []byte(`{"error":"Use POST for MCP Streamable HTTP JSON-RPC requests"}`),
		}

	case http.MethodDelete:
		if sid := strings.TrimSpace(req.Headers.Get("Mcp-Session-Id")); sid != "" {
			p.mu.Lock()
			delete(p.sessions, sid)
			p.mu.Unlock()
		}
		return pluginapi.ManagementResponse{
			StatusCode: http.StatusNoContent,
			Headers:    http.Header{},
		}

	case http.MethodPost:
		return p.handleMCPPost(host, req)

	default:
		return pluginapi.ManagementResponse{
			StatusCode: http.StatusMethodNotAllowed,
			Headers:    http.Header{"Allow": []string{"POST, DELETE"}},
			Body:       []byte(`{"error":"method not allowed"}`),
		}
	}
}

func (p *mcpBridgePlugin) handleMCPPost(host modelHost, req pluginapi.ManagementRequest) pluginapi.ManagementResponse {
	trimmed := strings.TrimSpace(string(req.Body))
	if trimmed == "" {
		return mcpJSONResponse(http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: -32700, Message: "Empty request body"},
		}, "")
	}

	// Support single JSON-RPC object or JSON-RPC batch array
	if strings.HasPrefix(trimmed, "[") {
		var batch []rpcRequest
		if err := json.Unmarshal([]byte(trimmed), &batch); err != nil {
			return mcpJSONResponse(http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "Invalid JSON-RPC batch: " + err.Error()},
			}, "")
		}
		responses := make([]rpcResponse, 0, len(batch))
		var sessionHeader string
		for _, item := range batch {
			resp, sid := p.dispatchRPC(host, req.Headers, item)
			if sid != "" {
				sessionHeader = sid
			}
			if resp != nil {
				responses = append(responses, *resp)
			}
		}
		if len(responses) == 0 {
			return pluginapi.ManagementResponse{StatusCode: http.StatusAccepted, Headers: http.Header{}}
		}
		return mcpJSONResponse(http.StatusOK, responses, sessionHeader)
	}

	var single rpcRequest
	if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
		return mcpJSONResponse(http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: -32700, Message: "Parse error: " + err.Error()},
		}, "")
	}

	resp, sid := p.dispatchRPC(host, req.Headers, single)
	if resp == nil {
		return pluginapi.ManagementResponse{StatusCode: http.StatusAccepted, Headers: http.Header{}}
	}
	return mcpJSONResponse(http.StatusOK, resp, sid)
}

func mcpJSONResponse(status int, payload any, sessionID string) pluginapi.ManagementResponse {
	b, _ := json.Marshal(payload)
	h := http.Header{"Content-Type": []string{"application/json"}}
	if sessionID != "" {
		h.Set("Mcp-Session-Id", sessionID)
	}
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    h,
		Body:       b,
	}
}

func (p *mcpBridgePlugin) dispatchRPC(host modelHost, reqHeaders http.Header, msg rpcRequest) (*rpcResponse, string) {
	if msg.JSONRPC != "2.0" {
		id := msg.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32600, Message: "Invalid JSON-RPC 2.0 request"},
		}, ""
	}

	// Notifications have no ID -> no response
	if len(msg.ID) == 0 || string(msg.ID) == "undefined" {
		return nil, ""
	}

	switch msg.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(msg.Params, &params)
		ver := "2025-03-26"
		if supportedProtocolVersions[params.ProtocolVersion] {
			ver = params.ProtocolVersion
		}
		sid := newSessionID()
		p.mu.Lock()
		p.sessions[sid] = time.Now()
		p.mu.Unlock()
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Result: map[string]any{
				"protocolVersion": ver,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": "cpa-plugin-mcp", "version": pluginVersion},
			},
		}, sid

	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: map[string]any{}}, ""

	case "tools/list":
		p.mu.Lock()
		cfg := p.config
		p.mu.Unlock()
		snap := p.discoverCompanions(reqHeaders, false)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Result:  map[string]any{"tools": p.activeToolDefinitions(cfg, snap)},
		}, ""

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &rpcError{Code: -32602, Message: "Invalid tools/call parameters"},
			}, ""
		}
		result, err := p.executeMCPTool(host, reqHeaders, params.Name, params.Arguments)
		if err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{
						{"type": "text", "text": fmt.Sprintf("Error calling %s: %v", params.Name, err)},
					},
				},
			}, ""
		}
		return &rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: result}, ""

	default:
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error:   &rpcError{Code: -32601, Message: "Method not found: " + msg.Method},
		}, ""
	}
}

func stringArg(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func combinePromptContext(prompt, ctxText string) string {
	if ctxText == "" {
		return prompt
	}
	return prompt + "\n\n<context>\n" + ctxText + "\n</context>"
}

func extractContentText(val any) string {
	switch v := val.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			switch p := item.(type) {
			case string:
				if p != "" {
					parts = append(parts, p)
				}
			case map[string]any:
				if t, ok := p["text"].(string); ok && t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func (p *mcpBridgePlugin) invokeModel(host modelHost, model string, messages []map[string]string, sessionID string, temp *float64, maxTokens int) (string, string, int64, error) {
	if host == nil {
		return "", "", 0, fmt.Errorf("CLIProxyAPI host callback is unavailable")
	}
	reqObj := map[string]any{
		"model":    model,
		"messages": messages,
		"stream":   false,
	}
	if temp != nil {
		reqObj["temperature"] = *temp
	}
	if maxTokens > 0 {
		reqObj["max_tokens"] = maxTokens
	}
	rawBody, _ := json.Marshal(reqObj)
	hdrs := http.Header{}
	if sessionID != "" {
		hdrs.Set("X-Session-Id", sessionID)
	}

	started := time.Now()
	resp, err := host.Execute(pluginapi.HostModelExecutionRequest{
		EntryProtocol: "openai",
		ExitProtocol:  "openai",
		Model:         model,
		Stream:        false,
		Body:          rawBody,
		Headers:       hdrs,
	})
	ms := time.Since(started).Milliseconds()
	if err != nil {
		return "", "", ms, err
	}
	if resp.StatusCode != 0 && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		detail := strings.TrimSpace(string(resp.Body))
		if len(detail) > 400 {
			detail = detail[:400]
		}
		return "", "", ms, fmt.Errorf("model %s returned HTTP %d: %s", model, resp.StatusCode, detail)
	}

	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		return "", "", ms, fmt.Errorf("failed to decode model response: %w", err)
	}
	text := ""
	if len(parsed.Choices) > 0 {
		text = strings.TrimSpace(extractContentText(parsed.Choices[0].Message.Content))
	}
	resolved := resp.Headers.Get("X-Router-Model")
	if resolved == "" {
		resolved = resp.Headers.Get("X-Council-Chairman")
	}
	if resolved == "" {
		resolved = parsed.Model
	}
	if resolved == "" {
		resolved = model
	}
	return text, resolved, ms, nil
}

func (p *mcpBridgePlugin) executeMCPTool(host modelHost, reqHeaders http.Header, name string, args map[string]any) (map[string]any, error) {
	p.mu.Lock()
	cfg := p.config
	p.mu.Unlock()

	switch name {
	case "list_models":
		started := time.Now()
		if host == nil {
			return nil, fmt.Errorf("host callback unavailable")
		}
		models, err := host.Catalog()
		ms := time.Since(started).Milliseconds()
		if err != nil {
			p.recordCall("list_models", "", ms, false, err.Error())
			return nil, err
		}
		snap := p.discoverCompanions(reqHeaders, false)
		seen := make(map[string]bool, len(models)+len(snap.LLMCouncil.Models)+len(snap.SmartAutoRouter.Models))
		filter := strings.ToLower(stringArg(args, "filter"))
		lines := make([]string, 0, len(models))
		addLine := func(modelID, provider string) {
			key := strings.ToLower(modelID)
			if modelID == "" || seen[key] {
				return
			}
			seen[key] = true
			if filter != "" && !strings.Contains(key, filter) && !strings.Contains(strings.ToLower(provider), filter) {
				return
			}
			lines = append(lines, fmt.Sprintf("- %s (%s)", modelID, provider))
		}
		for _, m := range models {
			addLine(m.Model, m.Provider)
		}
		if snap.LLMCouncil.State == companionStateAvailable {
			for _, m := range snap.LLMCouncil.Models {
				addLine(m, "plugin/llm-council")
			}
		}
		if snap.SmartAutoRouter.State == companionStateAvailable {
			for _, m := range snap.SmartAutoRouter.Models {
				addLine(m, "plugin/smart-auto-router")
			}
		}
		slices.Sort(lines)
		p.recordCall("list_models", "", ms, true, filter)
		if len(lines) == 0 {
			return mcpTextResult(fmt.Sprintf("No CLIProxyAPI models matched filter %q.", filter)), nil
		}
		return mcpTextResult(fmt.Sprintf("CLIProxyAPI models (%d):\n%s", len(lines), strings.Join(lines, "\n"))), nil

	case "ask_council":
		prompt := stringArg(args, "prompt")
		if prompt == "" {
			return nil, fmt.Errorf("missing required argument: prompt")
		}
		mode := stringArg(args, "mode")
		preset := stringArg(args, "preset")
		snap := p.discoverCompanions(reqHeaders, false)
		customCouncil := !strings.EqualFold(cfg.CouncilModel, "council") || !strings.EqualFold(cfg.CouncilFastModel, "council-fast")
		if snap.LLMCouncil.isUnavailable() && !customCouncil {
			reason := "not installed"
			if snap.LLMCouncil.State == companionStateDisabled {
				reason = "disabled"
			}
			return nil, fmt.Errorf("ask_council requires the optional 'llm-council' plugin (currently %s) or a custom 'council_model' in mcp-bridge config. Install/enable 'llm-council' from the CLIProxyAPI Plugins Store, or use 'parallel_compare' or 'ask_model' directly", reason)
		}
		model := resolveCouncilModel(cfg, snap, mode, preset)
		userContent := combinePromptContext(prompt, stringArg(args, "context"))
		text, resolved, ms, err := p.invokeModel(host, model, []map[string]string{{"role": "user", "content": userContent}}, "", nil, 0)
		p.recordCall("ask_council", resolved, ms, err == nil, prompt)
		if err != nil {
			if isModelUnavailableError(err) {
				return nil, fmt.Errorf("model %q is unavailable (%v). If you want multi-model council deliberation, install/enable the optional 'llm-council' plugin or set 'council_model' in mcp-bridge config; otherwise use 'parallel_compare' or 'ask_model'", model, err)
			}
			return nil, err
		}
		return mcpTextResult(fmt.Sprintf("[CLIProxyAPI | requested=%s | resolved=%s | latency=%dms]\n\n%s", model, resolved, ms, text)), nil

	case "cross_review":
		subject := stringArg(args, "subject")
		if subject == "" {
			return nil, fmt.Errorf("missing required argument: subject")
		}
		explicitReviewer := stringArg(args, "reviewer_model")
		model := explicitReviewer
		if model == "" {
			snap := p.discoverCompanions(reqHeaders, false)
			customReview := !strings.EqualFold(cfg.ReviewModel, "auto-review")
			if snap.SmartAutoRouter.isUnavailable() && !customReview {
				reason := "not installed"
				if snap.SmartAutoRouter.State == companionStateDisabled {
					reason = "disabled"
				}
				return nil, fmt.Errorf("cross_review defaults to 'auto-review', which requires the optional 'smart-auto-router' plugin (currently %s). Pass 'reviewer_model' explicitly (call list_models first) or set 'review_model' in mcp-bridge config", reason)
			}
			model = resolveRouterModel(cfg, snap, "review")
		}
		focus := stringArg(args, "focus")
		sysPrompt := "You are a strict, adversarial senior software engineer performing a cross-family second-opinion review. Report ONLY concrete bugs, security vulnerabilities, race conditions, data loss risks, performance traps, and missed edge cases. Skip stylistic nitpicks and praise. Group findings by severity (Critical / High / Medium) with concise, actionable fixes."
		userPrompt := "Review the following artifact critically and report real bugs, security risks, or missed edge cases:\n\n" + subject
		if focus != "" {
			userPrompt = fmt.Sprintf("Review the following artifact with special focus on: %s\n\n%s", focus, subject)
		}
		text, resolved, ms, err := p.invokeModel(host, model, []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userPrompt},
		}, "claude-code-cross-review", nil, 0)
		p.recordCall("cross_review", resolved, ms, err == nil, focus+" "+subject)
		if err != nil {
			if explicitReviewer == "" && isModelUnavailableError(err) {
				return nil, fmt.Errorf("default reviewer model %q is unavailable (%v). Pass 'reviewer_model' explicitly, set 'review_model' in mcp-bridge config, or install/enable the optional 'smart-auto-router' plugin", model, err)
			}
			return nil, err
		}
		return mcpTextResult(fmt.Sprintf("[CLIProxyAPI | requested=%s | resolved=%s | latency=%dms]\n\n%s", model, resolved, ms, text)), nil

	case "ask_smart_router":
		prompt := stringArg(args, "prompt")
		if prompt == "" {
			return nil, fmt.Errorf("missing required argument: prompt")
		}
		mode := stringArg(args, "mode")
		snap := p.discoverCompanions(reqHeaders, false)
		customRouter := !strings.EqualFold(cfg.SmartRouterModel, "smart-auto") || !strings.EqualFold(cfg.SmartMaxModel, "auto-max")
		if snap.SmartAutoRouter.isUnavailable() && !customRouter {
			reason := "not installed"
			if snap.SmartAutoRouter.State == companionStateDisabled {
				reason = "disabled"
			}
			return nil, fmt.Errorf("ask_smart_router requires the optional 'smart-auto-router' plugin (currently %s) or a custom 'smart_router_model' in mcp-bridge config. Install/enable 'smart-auto-router' from the CLIProxyAPI Plugins Store, or use 'ask_model' or 'ask_with_fallback' directly", reason)
		}
		model := resolveRouterModel(cfg, snap, mode)
		if ovr := stringArg(args, "override"); ovr != "" {
			prompt = ovr + " " + prompt
		}
		sid := stringArg(args, "session_id")
		if sid == "" {
			sid = "claude-code-mcp"
		}
		userContent := combinePromptContext(prompt, stringArg(args, "context"))
		text, resolved, ms, err := p.invokeModel(host, model, []map[string]string{{"role": "user", "content": userContent}}, sid, nil, 0)
		p.recordCall("ask_smart_router", resolved, ms, err == nil, prompt)
		if err != nil {
			if isModelUnavailableError(err) {
				return nil, fmt.Errorf("model %q is unavailable (%v). Install/enable the optional 'smart-auto-router' plugin or set 'smart_router_model' in mcp-bridge config; otherwise use 'ask_model' or 'ask_with_fallback'", model, err)
			}
			return nil, err
		}
		return mcpTextResult(fmt.Sprintf("[CLIProxyAPI | requested=%s | resolved=%s | latency=%dms]\n\n%s", model, resolved, ms, text)), nil

	case "ask_model":
		model := stringArg(args, "model")
		prompt := stringArg(args, "prompt")
		if model == "" || prompt == "" {
			return nil, fmt.Errorf("missing required arguments: model and prompt")
		}
		msgs := make([]map[string]string, 0, 2)
		if sys := stringArg(args, "system_prompt"); sys != "" {
			msgs = append(msgs, map[string]string{"role": "system", "content": sys})
		}
		msgs = append(msgs, map[string]string{"role": "user", "content": combinePromptContext(prompt, stringArg(args, "context"))})
		var temp *float64
		if t, ok := args["temperature"].(float64); ok {
			temp = &t
		}
		maxTok := 0
		if mt, ok := args["max_tokens"].(float64); ok {
			maxTok = int(mt)
		}
		text, resolved, ms, err := p.invokeModel(host, model, msgs, "", temp, maxTok)
		p.recordCall("ask_model", resolved, ms, err == nil, prompt)
		if err != nil {
			return nil, err
		}
		return mcpTextResult(fmt.Sprintf("[CLIProxyAPI | requested=%s | resolved=%s | latency=%dms]\n\n%s", model, resolved, ms, text)), nil

	case "ask_with_fallback":
		prompt := stringArg(args, "prompt")
		models := stringSliceArg(args, "models")
		system := stringArg(args, "system")
		temp := optionalFloatArg(args, "temperature")
		maxTok := optionalIntArg(args, "max_tokens", 0)
		timeoutSec := optionalIntArg(args, "timeout_seconds", defaultToolTimeoutSeconds)
		res, err := p.runAskWithFallback(context.Background(), host, prompt, models, system, temp, maxTok, time.Duration(timeoutSec)*time.Second)
		if err != nil {
			return nil, err
		}
		return mcpJSONResult(res), nil

	case "parallel_compare":
		prompt := stringArg(args, "prompt")
		models := stringSliceArg(args, "models")
		system := stringArg(args, "system")
		temp := optionalFloatArg(args, "temperature")
		maxTok := optionalIntArg(args, "max_tokens", 0)
		timeoutSec := optionalIntArg(args, "timeout_seconds", defaultToolTimeoutSeconds)
		includeDiff := optionalBoolArg(args, "include_diff", true)
		res, err := p.runParallelCompare(context.Background(), host, prompt, models, system, temp, maxTok, time.Duration(timeoutSec)*time.Second, includeDiff)
		if err != nil {
			return nil, err
		}
		return mcpJSONResult(res), nil

	case "handoff_save":
		started := time.Now()
		if p.handoffs == nil {
			return nil, fmt.Errorf("handoff store is unavailable")
		}
		rawCtx, _ := args["context"].(string)
		in := handoffInput{
			ID:        stringArg(args, "id"),
			Title:     stringArg(args, "title"),
			Summary:   stringArg(args, "summary"),
			Source:    stringArg(args, "source"),
			Target:    stringArg(args, "target"),
			Decisions: stringSliceArg(args, "decisions"),
			NextSteps: stringSliceArg(args, "next_steps"),
			Files:     stringSliceArg(args, "files"),
			Tags:      stringSliceArg(args, "tags"),
			Context:   rawCtx,
		}
		rec, _, err := p.handoffs.Save(in)
		p.recordCall("handoff_save", rec.ID, time.Since(started).Milliseconds(), err == nil, in.Title)
		if err != nil {
			return nil, err
		}
		return mcpJSONResult(rec), nil

	case "handoff_get":
		started := time.Now()
		if p.handoffs == nil {
			return nil, fmt.Errorf("handoff store is unavailable")
		}
		id := stringArg(args, "id")
		tag := stringArg(args, "tag")
		source := stringArg(args, "source")
		rec, ok := p.handoffs.Get(id, tag, source)
		p.recordCall("handoff_get", id, time.Since(started).Milliseconds(), ok, id)
		if !ok {
			return nil, fmt.Errorf("handoff not found")
		}
		return mcpJSONResult(handoffGetResponse{
			handoffRecord: rec,
			Markdown:      formatHandoffMarkdown(rec),
		}), nil

	case "handoff_list":
		started := time.Now()
		if p.handoffs == nil {
			return nil, fmt.Errorf("handoff store is unavailable")
		}
		tag := stringArg(args, "tag")
		source := stringArg(args, "source")
		limit := optionalIntArg(args, "limit", defaultHandoffListLimit)
		items := p.handoffs.List(tag, source, limit)
		p.recordCall("handoff_list", "", time.Since(started).Milliseconds(), true, fmt.Sprintf("count=%d", len(items)))
		return mcpJSONResult(map[string]any{
			"count":    len(items),
			"handoffs": items,
		}), nil

	case "handoff_delete":
		started := time.Now()
		if p.handoffs == nil {
			return nil, fmt.Errorf("handoff store is unavailable")
		}
		id := stringArg(args, "id")
		clearAll := optionalBoolArg(args, "clear_all", false)
		if !clearAll && id == "" {
			return nil, fmt.Errorf("must specify id or clear_all: true")
		}
		if clearAll {
			deleted, err := p.handoffs.ClearAll()
			p.recordCall("handoff_delete", "all", time.Since(started).Milliseconds(), err == nil, fmt.Sprintf("deleted=%d", deleted))
			if err != nil {
				return nil, err
			}
			return mcpJSONResult(map[string]any{
				"deleted":   deleted,
				"clear_all": true,
			}), nil
		}
		deleted, err := p.handoffs.Delete(id)
		p.recordCall("handoff_delete", id, time.Since(started).Milliseconds(), err == nil && deleted, id)
		if err != nil {
			return nil, err
		}
		if !deleted {
			return nil, fmt.Errorf("handoff not found: %s", id)
		}
		return mcpJSONResult(map[string]any{
			"deleted": 1,
			"id":      id,
		}), nil

	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func mcpTextResult(text string) map[string]any {
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
	}
}
