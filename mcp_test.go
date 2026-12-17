package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type fakeMCPHost struct {
	mu      sync.Mutex
	catalog []catalogModel
	calls   []pluginapi.HostModelExecutionRequest
	execFn  func(req pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error)
}

func (f *fakeMCPHost) Catalog() ([]catalogModel, error)  { return f.catalog, nil }
func (f *fakeMCPHost) Log(_, _ string, _ map[string]any) {}

func (f *fakeMCPHost) Execute(req pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	fn := f.execFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	if req.Model == "fail-model" {
		return pluginapi.HostModelExecutionResponse{StatusCode: 502, Body: []byte(`{"error":"bad gateway"}`)}, nil
	}
	return okModelResp(req.Model, "answer from "+req.Model), nil
}

func okModelResp(model, content string) pluginapi.HostModelExecutionResponse {
	b, _ := json.Marshal(map[string]any{
		"model":   model,
		"choices": []map[string]any{{"message": map[string]any{"role": "assistant", "content": content}}},
	})
	return pluginapi.HostModelExecutionResponse{
		StatusCode: 200,
		Headers:    http.Header{"X-Router-Model": []string{model}},
		Body:       b,
	}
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

	// 4. tools/list returns all 11 tools
	listResp := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`),
	})
	if listResp.StatusCode != 200 {
		t.Fatalf("unexpected tools/list status %d: %s", listResp.StatusCode, string(listResp.Body))
	}
	var listParsed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listResp.Body, &listParsed); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listParsed.Result.Tools) != 11 {
		t.Fatalf("expected 11 tools, got %d: %s", len(listParsed.Result.Tools), string(listResp.Body))
	}
	toolSet := make(map[string]bool, len(listParsed.Result.Tools))
	for _, tl := range listParsed.Result.Tools {
		toolSet[tl.Name] = true
	}
	for _, want := range []string{
		"list_models", "ask_council", "cross_review", "ask_smart_router", "ask_model",
		"ask_with_fallback", "parallel_compare",
		"handoff_save", "handoff_get", "handoff_list", "handoff_delete",
	} {
		if !toolSet[want] {
			t.Fatalf("missing tool %q in tools/list", want)
		}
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

func newTestPlugin(t *testing.T, extraYAML string) *mcpBridgePlugin {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "handoffs.json")
	cfgYAML := fmt.Sprintf("enabled: true\nhandoff_store_path: %q\n%s", storePath, extraYAML)
	p, meta, err := newMCPBridgePlugin([]byte(cfgYAML), nil)
	if err != nil {
		t.Fatalf("newMCPBridgePlugin: %v", err)
	}
	if meta.Name == "" || meta.Version != "1.0.1" || meta.Author == "" || meta.GitHubRepository == "" {
		t.Fatalf("unexpected metadata: %+v", meta)
	}
	return p
}

func TestDecodeMCPConfigBackwardCompat(t *testing.T) {
	cfg, err := decodeMCPConfig([]byte("enabled: true\ncouncil_model: custom-council\n"))
	if err != nil {
		t.Fatalf("decodeMCPConfig: %v", err)
	}
	if cfg.CouncilModel != "custom-council" {
		t.Fatalf("expected custom-council, got %s", cfg.CouncilModel)
	}
	if cfg.MaxHandoffs != defaultMaxHandoffs {
		t.Fatalf("expected default max_handoffs=%d, got %d", defaultMaxHandoffs, cfg.MaxHandoffs)
	}
	if cfg.HandoffStorePath == "" {
		t.Fatalf("expected default handoff_store_path to be populated")
	}

	clamped, err := decodeMCPConfig([]byte("max_handoffs: -5\n"))
	if err != nil {
		t.Fatalf("decodeMCPConfig clamped: %v", err)
	}
	if clamped.MaxHandoffs != defaultMaxHandoffs {
		t.Fatalf("expected clamped max_handoffs=%d, got %d", defaultMaxHandoffs, clamped.MaxHandoffs)
	}
}

func TestAskWithFallback(t *testing.T) {
	p := newTestPlugin(t, "")
	releaseSlow := make(chan struct{})
	defer close(releaseSlow)

	h := &fakeMCPHost{
		execFn: func(req pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
			switch req.Model {
			case "model-ok":
				return okModelResp(req.Model, "primary answer"), nil
			case "model-backup":
				return okModelResp(req.Model, "backup answer"), nil
			case "model-err":
				return pluginapi.HostModelExecutionResponse{StatusCode: 500, Body: []byte("boom")}, nil
			case "model-slow":
				<-releaseSlow
				return okModelResp(req.Model, "too late"), nil
			default:
				return pluginapi.HostModelExecutionResponse{}, fmt.Errorf("unknown model %s", req.Model)
			}
		},
	}

	// Succeeds on first model.
	res, err := p.runAskWithFallback(context.Background(), h, "hello", []string{"model-ok", "model-backup"}, "be brief", nil, 0, time.Second)
	if err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	if res.Model != "model-ok" || res.FallbackUsed || res.Response != "primary answer" || len(res.Attempts) != 1 || !res.Attempts[0].OK {
		t.Fatalf("unexpected primary result: %+v", res)
	}

	// Falls back on error.
	res, err = p.runAskWithFallback(context.Background(), h, "hello", []string{"model-err", "model-backup"}, "", nil, 0, time.Second)
	if err != nil {
		t.Fatalf("expected fallback success, got %v", err)
	}
	if res.Model != "model-backup" || !res.FallbackUsed || len(res.Attempts) != 2 || res.Attempts[0].OK || !res.Attempts[1].OK {
		t.Fatalf("unexpected fallback-on-error result: %+v", res)
	}

	// Falls back on timeout without blocking on slow model.
	res, err = p.runAskWithFallback(context.Background(), h, "hello", []string{"model-slow", "model-backup"}, "", nil, 0, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("expected timeout fallback success, got %v", err)
	}
	if res.Model != "model-backup" || !res.FallbackUsed || len(res.Attempts) != 2 || !strings.Contains(res.Attempts[0].Error, "timed out") {
		t.Fatalf("unexpected timeout fallback result: %+v", res)
	}

	// All models fail returns error with attempts summary.
	_, err = p.runAskWithFallback(context.Background(), h, "hello", []string{"model-err", "model-slow"}, "", nil, 0, 40*time.Millisecond)
	if err == nil {
		t.Fatalf("expected error when all models fail")
	}
	if !strings.Contains(err.Error(), "model-err") || !strings.Contains(err.Error(), "model-slow") || !strings.Contains(err.Error(), "attempts") {
		t.Fatalf("expected attempts summary in error, got: %v", err)
	}

	// Validation errors.
	if _, err := p.runAskWithFallback(context.Background(), h, "hi", nil, "", nil, 0, time.Second); err == nil {
		t.Fatalf("expected error for empty models")
	}
}

func TestParallelCompare(t *testing.T) {
	p := newTestPlugin(t, "")
	releaseSlow := make(chan struct{})
	defer close(releaseSlow)

	h := &fakeMCPHost{
		execFn: func(req pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
			switch req.Model {
			case "model-a":
				time.Sleep(80 * time.Millisecond)
				return okModelResp(req.Model, "line one\nline two\nonly a"), nil
			case "model-b":
				time.Sleep(20 * time.Millisecond)
				return okModelResp(req.Model, "line one\nline two\nonly b"), nil
			case "model-fail":
				return pluginapi.HostModelExecutionResponse{StatusCode: 503, Body: []byte("unavailable")}, nil
			case "model-timeout":
				<-releaseSlow
				return okModelResp(req.Model, "never"), nil
			case "model-big-a":
				lines := make([]string, 150)
				for i := range lines {
					lines[i] = fmt.Sprintf("a-line-%d", i)
				}
				return okModelResp(req.Model, strings.Join(lines, "\n")), nil
			case "model-big-b":
				lines := make([]string, 150)
				for i := range lines {
					lines[i] = fmt.Sprintf("b-line-%d", i)
				}
				return okModelResp(req.Model, strings.Join(lines, "\n")), nil
			default:
				return okModelResp(req.Model, req.Model), nil
			}
		},
	}

	started := time.Now()
	res, err := p.runParallelCompare(context.Background(), h, "compare", []string{"model-a", "model-b", "model-fail", "model-timeout"}, "", nil, 0, 150*time.Millisecond, true)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("runParallelCompare: %v", err)
	}
	if elapsed >= 320*time.Millisecond {
		t.Fatalf("expected concurrent execution, elapsed=%s", elapsed)
	}
	if res.PromptChars != len("compare") || res.Succeeded != 2 || res.Failed != 2 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if res.FastestModel != "model-b" {
		t.Fatalf("expected fastest_model=model-b, got %s", res.FastestModel)
	}
	// Verify input order preserved.
	wantOrder := []string{"model-a", "model-b", "model-fail", "model-timeout"}
	for i, want := range wantOrder {
		if res.Results[i].Model != want {
			t.Fatalf("result[%d] model=%s, want %s", i, res.Results[i].Model, want)
		}
	}
	if !res.Results[0].OK || res.Results[0].LineCount != 3 || res.Results[0].WordCount != 6 {
		t.Fatalf("unexpected model-a metrics: %+v", res.Results[0])
	}
	if res.Results[2].OK || res.Results[3].OK || !strings.Contains(res.Results[3].Error, "timed out") {
		t.Fatalf("unexpected failure results: %+v %+v", res.Results[2], res.Results[3])
	}
	if len(res.PairwiseSimilarity) != 1 {
		t.Fatalf("expected 1 similarity pair, got %d", len(res.PairwiseSimilarity))
	}
	sim := res.PairwiseSimilarity[0].CosineSimilarity
	if sim <= 0.4 || sim >= 1.0 {
		t.Fatalf("expected partial similarity between 0.4 and 1.0, got %f", sim)
	}
	if res.LineDiff == nil || res.LineDiff.Truncated || len(res.LineDiff.CommonLines) != 2 || len(res.LineDiff.OnlyInA) != 1 || len(res.LineDiff.OnlyInB) != 1 {
		t.Fatalf("unexpected line_diff: %+v", res.LineDiff)
	}

	// include_diff=false omits line_diff.
	noDiff, err := p.runParallelCompare(context.Background(), h, "compare", []string{"model-a", "model-b"}, "", nil, 0, time.Second, false)
	if err != nil || noDiff.LineDiff != nil {
		t.Fatalf("expected nil line_diff when include_diff=false, got err=%v diff=%+v", err, noDiff.LineDiff)
	}

	// Truncation when diff exceeds 120 lines.
	big, err := p.runParallelCompare(context.Background(), h, "big", []string{"model-big-a", "model-big-b"}, "", nil, 0, time.Second, true)
	if err != nil || big.LineDiff == nil || !big.LineDiff.Truncated {
		t.Fatalf("expected truncated line_diff, got err=%v diff=%+v", err, big.LineDiff)
	}
	totalLines := len(big.LineDiff.OnlyInA) + len(big.LineDiff.OnlyInB) + len(big.LineDiff.CommonLines)
	if totalLines != maxLineDiffLines {
		t.Fatalf("expected %d capped diff lines, got %d", maxLineDiffLines, totalLines)
	}

	// Model count bounds.
	if _, err := p.runParallelCompare(context.Background(), h, "x", []string{"model-a"}, "", nil, 0, time.Second, true); err == nil {
		t.Fatalf("expected error for <2 models")
	}
	if _, err := p.runParallelCompare(context.Background(), h, "x", []string{"1", "2", "3", "4", "5", "6", "7"}, "", nil, 0, time.Second, true); err == nil {
		t.Fatalf("expected error for >6 models")
	}
}

func TestHandoffStore(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "handoffs.json")
	store, err := newHandoffStore(storePath, 3, "")
	if err != nil {
		t.Fatalf("newHandoffStore: %v", err)
	}

	baseTime := time.Date(2026, 12, 17, 7, 15, 0, 0, time.UTC)
	store.nowFn = func() time.Time { return baseTime }

	// Save with auto-generated ID.
	r1, created, err := store.Save(handoffInput{
		Title:     "Auth Refactor",
		Summary:   "Moved token checks into middleware.",
		Source:    "pi-desktop",
		Target:    "claude-code",
		Decisions: []string{"Keep bearer header"},
		NextSteps: []string{"Add tests"},
		Files:     []string{"auth.go"},
		Tags:      []string{"auth", "backend"},
		Context:   strings.Repeat("é", 40000), // > 64 KB UTF-8
	})
	if err != nil || !created {
		t.Fatalf("save r1: created=%v err=%v", created, err)
	}
	if r1.ID != "20261217-071500-auth-refactor" {
		t.Fatalf("unexpected generated id: %s", r1.ID)
	}
	if len(r1.Context) > maxHandoffContextBytes || !utf8.ValidString(r1.Context) {
		t.Fatalf("context truncation invalid: len=%d valid=%v", len(r1.Context), utf8.ValidString(r1.Context))
	}

	// Same-second duplicate title gets unique suffix.
	r1Dup, _, err := store.Save(handoffInput{
		Title:   "Auth Refactor",
		Summary: "Duplicate in same second.",
		Source:  "claude-code",
		Tags:    []string{"auth"},
	})
	if err != nil || r1Dup.ID == r1.ID || !strings.HasPrefix(r1Dup.ID, "20261217-071500-auth-refactor-") {
		t.Fatalf("expected unique suffixed id, got %s err=%v", r1Dup.ID, err)
	}

	// Sanitized custom ID.
	store.nowFn = func() time.Time { return baseTime.Add(10 * time.Second) }
	r2, created, err := store.Save(handoffInput{
		ID:      "../custom/id with spaces!!",
		Title:   "Custom Entry",
		Summary: "Testing sanitization.",
		Source:  "webui",
		Tags:    []string{"ui"},
	})
	if err != nil || !created || r2.ID != "custom-id-with-spaces" {
		t.Fatalf("unexpected sanitized id: %+v err=%v", r2, err)
	}

	// Update existing preserves created_at and updates updated_at.
	store.nowFn = func() time.Time { return baseTime.Add(20 * time.Second) }
	r2Upd, created, err := store.Save(handoffInput{
		ID:      r2.ID,
		Title:   "Custom Entry Updated",
		Summary: "Updated summary.",
		Source:  "webui",
		Tags:    []string{"ui"},
	})
	if err != nil || created || r2Upd.CreatedAt != r2.CreatedAt || r2Upd.UpdatedAt == r2.UpdatedAt {
		t.Fatalf("unexpected update: %+v created=%v err=%v", r2Upd, created, err)
	}

	// Get latest with source filter.
	got, ok := store.Get("latest", "auth", "pi-desktop")
	if !ok || got.ID != r1.ID {
		t.Fatalf("expected r1 for latest+auth+pi-desktop, got ok=%v rec=%+v", ok, got)
	}

	// Pruning when exceeding max_handoffs=3.
	store.nowFn = func() time.Time { return baseTime.Add(30 * time.Second) }
	r3, _, err := store.Save(handoffInput{
		ID:      "newest",
		Title:   "Newest",
		Summary: "Should prune oldest.",
		Tags:    []string{"release"},
	})
	if err != nil {
		t.Fatalf("save r3: %v", err)
	}
	items := store.List("", "", 10)
	if len(items) != 3 || items[0].ID != r3.ID || items[1].ID != r2.ID || items[2].ID != r1Dup.ID {
		t.Fatalf("unexpected list order/pruning: %+v", items)
	}
	if _, ok := store.Get(r1.ID, "", ""); ok {
		t.Fatalf("expected oldest record %s to be pruned", r1.ID)
	}

	// Verify atomic write left no temp files.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "handoffs.json" {
		t.Fatalf("unexpected files in store dir: %v", entries)
	}

	// Reload from disk preserves records.
	reloaded, err := newHandoffStore(storePath, 3, "")
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	if reloaded.Count() != 3 {
		t.Fatalf("expected 3 reloaded records, got %d", reloaded.Count())
	}
	if md := formatHandoffMarkdown(r1); !strings.Contains(md, "# Auth Refactor") || !strings.Contains(md, "- [ ] Add tests") {
		t.Fatalf("unexpected markdown: %s", md)
	}

	// Delete & ClearAll.
	deleted, err := reloaded.Delete(r2.ID)
	if err != nil || !deleted || reloaded.Count() != 2 {
		t.Fatalf("delete failed: deleted=%v count=%d err=%v", deleted, reloaded.Count(), err)
	}
	n, err := reloaded.ClearAll()
	if err != nil || n != 2 || reloaded.Count() != 0 {
		t.Fatalf("clear_all failed: n=%d count=%d err=%v", n, reloaded.Count(), err)
	}

	// In-memory fallback when path is empty.
	mem, err := newHandoffStore("", 5, "")
	if err != nil || mem.Note() == "" {
		t.Fatalf("expected in-memory store with note, got err=%v note=%q", err, mem.Note())
	}
}

func callMCPToolText(t *testing.T, p *mcpBridgePlugin, h modelHost, name string, args map[string]any) (string, bool) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	resp := handleManagementRequest(p, h, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   mcpEndpointPath,
		Body:   body,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tool %s HTTP %d: %s", name, resp.StatusCode, string(resp.Body))
	}
	var parsed struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp.Body, &parsed); err != nil {
		t.Fatalf("decode tool %s response: %v", name, err)
	}
	if len(parsed.Result.Content) == 0 {
		t.Fatalf("tool %s returned empty content", name)
	}
	return parsed.Result.Content[0].Text, parsed.Result.IsError
}

func TestMCPNewToolsViaJSONRPC(t *testing.T) {
	p := newTestPlugin(t, "")
	h := &fakeMCPHost{}

	// ask_with_fallback
	text, isErr := callMCPToolText(t, p, h, "ask_with_fallback", map[string]any{
		"prompt": "hello",
		"models": []string{"fail-model", "model-b"},
	})
	if isErr || !strings.Contains(text, `"fallback_used": true`) || !strings.Contains(text, `"model": "model-b"`) {
		t.Fatalf("unexpected ask_with_fallback: isErr=%v text=%s", isErr, text)
	}

	// parallel_compare
	text, isErr = callMCPToolText(t, p, h, "parallel_compare", map[string]any{
		"prompt": "hello",
		"models": []string{"model-a", "model-b"},
	})
	if isErr || !strings.Contains(text, `"succeeded": 2`) || !strings.Contains(text, `"pairwise_similarity"`) || !strings.Contains(text, `"line_diff"`) {
		t.Fatalf("unexpected parallel_compare: isErr=%v text=%s", isErr, text)
	}

	// handoff_save -> handoff_list -> handoff_get -> handoff_delete
	text, isErr = callMCPToolText(t, p, h, "handoff_save", map[string]any{
		"id":      "sess-1",
		"title":   "Bridge Test",
		"summary": "Passing context from PI-Desktop.",
		"source":  "pi-desktop",
		"tags":    []string{"sync"},
	})
	if isErr || !strings.Contains(text, `"id": "sess-1"`) {
		t.Fatalf("unexpected handoff_save: isErr=%v text=%s", isErr, text)
	}

	text, isErr = callMCPToolText(t, p, h, "handoff_list", map[string]any{"tag": "sync"})
	if isErr || !strings.Contains(text, `"count": 1`) || !strings.Contains(text, `"sess-1"`) {
		t.Fatalf("unexpected handoff_list: isErr=%v text=%s", isErr, text)
	}

	text, isErr = callMCPToolText(t, p, h, "handoff_get", map[string]any{"id": "latest", "source": "pi-desktop"})
	if isErr || !strings.Contains(text, `"markdown"`) || !strings.Contains(text, "# Bridge Test") {
		t.Fatalf("unexpected handoff_get: isErr=%v text=%s", isErr, text)
	}

	text, isErr = callMCPToolText(t, p, h, "handoff_delete", map[string]any{})
	if !isErr {
		t.Fatalf("expected error when neither id nor clear_all provided, got %s", text)
	}

	text, isErr = callMCPToolText(t, p, h, "handoff_delete", map[string]any{"id": "sess-1"})
	if isErr || !strings.Contains(text, `"deleted": 1`) {
		t.Fatalf("unexpected handoff_delete: isErr=%v text=%s", isErr, text)
	}
}

func TestManagementHandoffEndpoints(t *testing.T) {
	p := newTestPlugin(t, "")
	endpoint := mgmtBasePath + "/handoffs"

	// POST create -> 201
	postResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   endpoint,
		Body:   []byte(`{"id":"h1","title":"First","summary":"Initial state","source":"pi-desktop","tags":["alpha"]}`),
	})
	if postResp.StatusCode != http.StatusCreated || !strings.Contains(string(postResp.Body), `"markdown"`) {
		t.Fatalf("expected 201 on POST, got %d: %s", postResp.StatusCode, string(postResp.Body))
	}

	// POST update -> 200
	updResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   endpoint,
		Body:   []byte(`{"id":"h1","title":"First Updated","summary":"Updated state","source":"pi-desktop","tags":["alpha"]}`),
	})
	if updResp.StatusCode != http.StatusOK || !strings.Contains(string(updResp.Body), "First Updated") {
		t.Fatalf("expected 200 on POST update, got %d: %s", updResp.StatusCode, string(updResp.Body))
	}

	// POST invalid -> 400
	badResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodPost,
		Path:   endpoint,
		Body:   []byte(`{"title":"Missing summary"}`),
	})
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid POST, got %d", badResp.StatusCode)
	}

	// GET list filtered
	listResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   endpoint,
		Query:  url.Values{"tag": []string{"alpha"}, "source": []string{"pi-desktop"}},
	})
	if listResp.StatusCode != http.StatusOK || !strings.Contains(string(listResp.Body), `"count":1`) {
		t.Fatalf("unexpected GET list: %d %s", listResp.StatusCode, string(listResp.Body))
	}

	// GET single by id=latest
	getResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodGet,
		Path:   endpoint,
		Query:  url.Values{"id": []string{"latest"}},
	})
	if getResp.StatusCode != http.StatusOK || !strings.Contains(string(getResp.Body), "# First Updated") {
		t.Fatalf("unexpected GET latest: %d %s", getResp.StatusCode, string(getResp.Body))
	}

	// DELETE by query id
	delResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodDelete,
		Path:   endpoint,
		Query:  url.Values{"id": []string{"h1"}},
	})
	if delResp.StatusCode != http.StatusOK || !strings.Contains(string(delResp.Body), `"deleted":1`) {
		t.Fatalf("unexpected DELETE: %d %s", delResp.StatusCode, string(delResp.Body))
	}

	// DELETE missing -> 404
	missResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodDelete,
		Path:   endpoint,
		Body:   []byte(`{"id":"h1"}`),
	})
	if missResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on missing DELETE, got %d", missResp.StatusCode)
	}

	// POST two then DELETE clear_all
	handleManagementRequest(p, nil, pluginapi.ManagementRequest{Method: http.MethodPost, Path: endpoint, Body: []byte(`{"title":"A","summary":"a"}`)})
	handleManagementRequest(p, nil, pluginapi.ManagementRequest{Method: http.MethodPost, Path: endpoint, Body: []byte(`{"title":"B","summary":"b"}`)})
	clearResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{
		Method: http.MethodDelete,
		Path:   endpoint,
		Body:   []byte(`{"clear_all":true}`),
	})
	if clearResp.StatusCode != http.StatusOK || !strings.Contains(string(clearResp.Body), `"deleted":2`) {
		t.Fatalf("unexpected clear_all DELETE: %d %s", clearResp.StatusCode, string(clearResp.Body))
	}

	// PUT -> 405
	putResp := handleManagementRequest(p, nil, pluginapi.ManagementRequest{Method: http.MethodPut, Path: endpoint})
	if putResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on PUT, got %d", putResp.StatusCode)
	}
}
