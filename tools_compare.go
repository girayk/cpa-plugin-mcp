package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	defaultToolTimeoutSeconds = 60
	minCompareModels          = 2
	maxCompareModels          = 6
	maxLineDiffLines          = 120
)

type modelCallOutcome struct {
	text     string
	resolved string
	ms       int64
	err      error
}

type fallbackAttempt struct {
	Model      string `json:"model"`
	OK         bool   `json:"ok"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

type fallbackResult struct {
	Model        string            `json:"model"`
	Response     string            `json:"response"`
	FallbackUsed bool              `json:"fallback_used"`
	DurationMs   int64             `json:"duration_ms"`
	Attempts     []fallbackAttempt `json:"attempts"`
}

type compareModelResult struct {
	Model      string `json:"model"`
	OK         bool   `json:"ok"`
	Response   string `json:"response"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
	CharCount  int    `json:"char_count"`
	WordCount  int    `json:"word_count"`
	LineCount  int    `json:"line_count"`
}

type pairwiseSimilarity struct {
	ModelA           string  `json:"model_a"`
	ModelB           string  `json:"model_b"`
	CosineSimilarity float64 `json:"cosine_similarity"`
}

type lineDiffSummary struct {
	ModelA      string   `json:"model_a"`
	ModelB      string   `json:"model_b"`
	CommonLines []string `json:"common_lines"`
	OnlyInA     []string `json:"only_in_a"`
	OnlyInB     []string `json:"only_in_b"`
	Truncated   bool     `json:"truncated"`
}

type parallelCompareResult struct {
	PromptChars        int                  `json:"prompt_chars"`
	TotalDurationMs    int64                `json:"total_duration_ms"`
	Succeeded          int                  `json:"succeeded"`
	Failed             int                  `json:"failed"`
	FastestModel       string               `json:"fastest_model"`
	Results            []compareModelResult `json:"results"`
	PairwiseSimilarity []pairwiseSimilarity `json:"pairwise_similarity"`
	LineDiff           *lineDiffSummary     `json:"line_diff,omitempty"`
}

func (p *mcpBridgePlugin) invokeModelWithTimeout(ctx context.Context, host modelHost, model string, messages []map[string]string, sessionID string, temp *float64, maxTokens int, timeout time.Duration) (string, string, int64, error) {
	if timeout <= 0 && ctx.Done() == nil {
		return p.invokeModel(host, model, messages, sessionID, temp, maxTokens)
	}
	callCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	started := time.Now()
	ch := make(chan modelCallOutcome, 1)
	go func() {
		text, resolved, ms, err := p.invokeModel(host, model, messages, sessionID, temp, maxTokens)
		ch <- modelCallOutcome{text: text, resolved: resolved, ms: ms, err: err}
	}()

	select {
	case res := <-ch:
		return res.text, res.resolved, res.ms, res.err
	case <-callCtx.Done():
		ms := time.Since(started).Milliseconds()
		if timeout > 0 {
			return "", "", ms, fmt.Errorf("model %s timed out after %s", model, timeout)
		}
		return "", "", ms, fmt.Errorf("model %s cancelled: %w", model, callCtx.Err())
	}
}

func stringSliceArg(args map[string]any, key string) []string {
	if args == nil {
		return nil
	}
	raw, ok := args[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func optionalFloatArg(args map[string]any, key string) *float64 {
	if args == nil {
		return nil
	}
	if v, ok := args[key].(float64); ok {
		return &v
	}
	return nil
}

func optionalIntArg(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	if v, ok := args[key].(float64); ok {
		return int(v)
	}
	return def
}

func optionalBoolArg(args map[string]any, key string, def bool) bool {
	if args == nil {
		return def
	}
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}

func buildSimpleMessages(system, prompt string) []map[string]string {
	msgs := make([]map[string]string, 0, 2)
	if system != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": system})
	}
	msgs = append(msgs, map[string]string{"role": "user", "content": prompt})
	return msgs
}

func mcpJSONResult(v any) map[string]any {
	b, _ := json.MarshalIndent(v, "", "  ")
	return mcpTextResult(string(b))
}

func (p *mcpBridgePlugin) runAskWithFallback(ctx context.Context, host modelHost, prompt string, models []string, system string, temp *float64, maxTokens int, timeout time.Duration) (fallbackResult, error) {
	if prompt == "" {
		return fallbackResult{}, fmt.Errorf("missing required argument: prompt")
	}
	if len(models) == 0 {
		return fallbackResult{}, fmt.Errorf("missing required argument: models must be a non-empty array")
	}
	if timeout < 0 {
		return fallbackResult{}, fmt.Errorf("timeout_seconds must be >= 0")
	}

	msgs := buildSimpleMessages(system, prompt)
	started := time.Now()
	attempts := make([]fallbackAttempt, 0, len(models))

	for i, model := range models {
		text, _, ms, err := p.invokeModelWithTimeout(ctx, host, model, msgs, "", temp, maxTokens, timeout)
		attempt := fallbackAttempt{
			Model:      model,
			OK:         err == nil,
			DurationMs: ms,
		}
		if err != nil {
			attempt.Error = err.Error()
			attempts = append(attempts, attempt)
			continue
		}
		attempts = append(attempts, attempt)
		totalMs := time.Since(started).Milliseconds()
		p.recordCall("ask_with_fallback", model, totalMs, true, prompt)
		return fallbackResult{
			Model:        model,
			Response:     text,
			FallbackUsed: i > 0,
			DurationMs:   totalMs,
			Attempts:     attempts,
		}, nil
	}

	totalMs := time.Since(started).Milliseconds()
	p.recordCall("ask_with_fallback", "", totalMs, false, prompt)
	summary, _ := json.Marshal(map[string]any{
		"error":       "all models failed",
		"duration_ms": totalMs,
		"attempts":    attempts,
	})
	return fallbackResult{}, fmt.Errorf("all models failed: %s", string(summary))
}

func countLines(text string) int {
	if text == "" {
		return 0
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Count(normalized, "\n") + 1
}

func tokenizeNGrams(text string) map[string]float64 {
	tokens := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(tokens) == 0 {
		return nil
	}
	tf := make(map[string]float64, len(tokens)*2)
	for i, tok := range tokens {
		tf[tok]++
		if i+1 < len(tokens) {
			tf[tok+"\x00"+tokens[i+1]]++
		}
	}
	return tf
}

func cosineSimilarity(a, b map[string]float64) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for k, va := range a {
		normA += va * va
		if vb, ok := b[k]; ok {
			dot += va * vb
		}
	}
	for _, vb := range b {
		normB += vb * vb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	sim := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	return math.Round(sim*10000) / 10000
}

func splitNormalizedLines(text string) []string {
	if text == "" {
		return nil
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Split(normalized, "\n")
}

func buildLineDiff(modelA, textA, modelB, textB string) *lineDiffSummary {
	linesA := splitNormalizedLines(textA)
	linesB := splitNormalizedLines(textB)

	countsB := make(map[string]int, len(linesB))
	for _, line := range linesB {
		countsB[line]++
	}

	rawCommon := make([]string, 0)
	rawOnlyA := make([]string, 0)
	for _, line := range linesA {
		if countsB[line] > 0 {
			rawCommon = append(rawCommon, line)
			countsB[line]--
		} else {
			rawOnlyA = append(rawOnlyA, line)
		}
	}

	rawOnlyB := make([]string, 0)
	if len(linesB) > 0 {
		countsA := make(map[string]int, len(linesA))
		for _, line := range linesA {
			countsA[line]++
		}
		for _, line := range linesB {
			if countsA[line] > 0 {
				countsA[line]--
			} else {
				rawOnlyB = append(rawOnlyB, line)
			}
		}
	}

	diff := &lineDiffSummary{
		ModelA:      modelA,
		ModelB:      modelB,
		CommonLines: []string{},
		OnlyInA:     []string{},
		OnlyInB:     []string{},
	}

	// Prioritize differing lines fairly before common lines so differences are not crowded out.
	remaining := maxLineDiffLines
	ia, ib := 0, 0
	for remaining > 0 && (ia < len(rawOnlyA) || ib < len(rawOnlyB)) {
		if ia < len(rawOnlyA) && remaining > 0 {
			diff.OnlyInA = append(diff.OnlyInA, rawOnlyA[ia])
			ia++
			remaining--
		}
		if ib < len(rawOnlyB) && remaining > 0 {
			diff.OnlyInB = append(diff.OnlyInB, rawOnlyB[ib])
			ib++
			remaining--
		}
	}
	ic := 0
	for remaining > 0 && ic < len(rawCommon) {
		diff.CommonLines = append(diff.CommonLines, rawCommon[ic])
		ic++
		remaining--
	}

	if ia < len(rawOnlyA) || ib < len(rawOnlyB) || ic < len(rawCommon) {
		diff.Truncated = true
	}
	return diff
}

func (p *mcpBridgePlugin) runParallelCompare(ctx context.Context, host modelHost, prompt string, models []string, system string, temp *float64, maxTokens int, timeout time.Duration, includeDiff bool) (parallelCompareResult, error) {
	if prompt == "" {
		return parallelCompareResult{}, fmt.Errorf("missing required argument: prompt")
	}
	if len(models) < minCompareModels || len(models) > maxCompareModels {
		return parallelCompareResult{}, fmt.Errorf("models must contain between %d and %d entries", minCompareModels, maxCompareModels)
	}
	if timeout < 0 {
		return parallelCompareResult{}, fmt.Errorf("timeout_seconds must be >= 0")
	}

	msgs := buildSimpleMessages(system, prompt)
	started := time.Now()
	results := make([]compareModelResult, len(models))

	var wg sync.WaitGroup
	wg.Add(len(models))
	for i, model := range models {
		go func(idx int, m string) {
			defer wg.Done()
			text, _, ms, err := p.invokeModelWithTimeout(ctx, host, m, msgs, "", temp, maxTokens, timeout)
			if err != nil {
				results[idx] = compareModelResult{
					Model:      m,
					OK:         false,
					DurationMs: ms,
					Error:      err.Error(),
				}
				return
			}
			results[idx] = compareModelResult{
				Model:      m,
				OK:         true,
				Response:   text,
				DurationMs: ms,
				CharCount:  utf8.RuneCountInString(text),
				WordCount:  len(strings.Fields(text)),
				LineCount:  countLines(text),
			}
		}(i, model)
	}
	wg.Wait()

	totalMs := time.Since(started).Milliseconds()
	succeeded := 0
	failed := 0
	fastestModel := ""
	var fastestMs int64
	okIndices := make([]int, 0, len(results))

	for i, r := range results {
		if r.OK {
			succeeded++
			okIndices = append(okIndices, i)
			if fastestModel == "" || r.DurationMs < fastestMs {
				fastestModel = r.Model
				fastestMs = r.DurationMs
			}
		} else {
			failed++
		}
	}

	vectors := make(map[int]map[string]float64, len(okIndices))
	for _, idx := range okIndices {
		vectors[idx] = tokenizeNGrams(results[idx].Response)
	}

	similarities := make([]pairwiseSimilarity, 0)
	for i := 0; i < len(okIndices); i++ {
		for j := i + 1; j < len(okIndices); j++ {
			aIdx, bIdx := okIndices[i], okIndices[j]
			similarities = append(similarities, pairwiseSimilarity{
				ModelA:           results[aIdx].Model,
				ModelB:           results[bIdx].Model,
				CosineSimilarity: cosineSimilarity(vectors[aIdx], vectors[bIdx]),
			})
		}
	}

	var diff *lineDiffSummary
	if includeDiff && len(okIndices) >= 2 {
		a := results[okIndices[0]]
		b := results[okIndices[1]]
		diff = buildLineDiff(a.Model, a.Response, b.Model, b.Response)
	}

	p.recordCall("parallel_compare", fastestModel, totalMs, succeeded > 0, prompt)
	return parallelCompareResult{
		PromptChars:        utf8.RuneCountInString(prompt),
		TotalDurationMs:    totalMs,
		Succeeded:          succeeded,
		Failed:             failed,
		FastestModel:       fastestModel,
		Results:            results,
		PairwiseSimilarity: similarities,
		LineDiff:           diff,
	}, nil
}
