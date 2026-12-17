package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxHandoffContextBytes  = 64 * 1024
	defaultHandoffListLimit = 20
	maxSummaryPreviewRunes  = 160
	maxHandoffIDLen         = 96
)

var errHandoffValidation = errors.New("invalid handoff")

type handoffRecord struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Summary   string   `json:"summary"`
	Source    string   `json:"source,omitempty"`
	Target    string   `json:"target,omitempty"`
	Decisions []string `json:"decisions,omitempty"`
	NextSteps []string `json:"next_steps,omitempty"`
	Files     []string `json:"files,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Context   string   `json:"context,omitempty"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
}

type handoffSummary struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Source         string   `json:"source,omitempty"`
	Target         string   `json:"target,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	UpdatedAt      string   `json:"updated_at"`
	SummaryPreview string   `json:"summary_preview"`
}

type handoffInput struct {
	ID        string   `json:"id,omitempty"`
	Title     string   `json:"title"`
	Summary   string   `json:"summary"`
	Source    string   `json:"source,omitempty"`
	Target    string   `json:"target,omitempty"`
	Decisions []string `json:"decisions,omitempty"`
	NextSteps []string `json:"next_steps,omitempty"`
	Files     []string `json:"files,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Context   string   `json:"context,omitempty"`
}

type handoffGetResponse struct {
	handoffRecord
	Markdown string `json:"markdown"`
}

type handoffStore struct {
	mu       sync.RWMutex
	path     string
	maxItems int
	note     string
	records  []handoffRecord
	nowFn    func() time.Time
}

func expandUserPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return p
	}
	return filepath.Join(home, p[2:])
}

func newHandoffStore(path string, maxItems int, note string) (*handoffStore, error) {
	if maxItems <= 0 {
		maxItems = defaultMaxHandoffs
	}
	resolved := expandUserPath(path)
	if resolved == "" && note == "" {
		note = "handoff_store_path is empty; running in memory only"
	}
	s := &handoffStore{
		path:     resolved,
		maxItems: maxItems,
		note:     note,
		records:  make([]handoffRecord, 0),
		nowFn:    func() time.Time { return time.Now().UTC() },
	}
	if resolved != "" {
		if err := s.loadLocked(); err != nil {
			s.note = fmt.Sprintf("failed to load handoff store (%v); starting empty until next save", err)
			return s, err
		}
	}
	return s, nil
}

func (s *handoffStore) Path() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.path
}

func (s *handoffStore) MaxItems() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.maxItems
}

func (s *handoffStore) Note() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.note
}

func (s *handoffStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.records)
}

func (s *handoffStore) SetMaxItems(maxItems int) {
	if maxItems <= 0 {
		maxItems = defaultMaxHandoffs
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maxItems = maxItems
	if len(s.records) > maxItems {
		prev := slices.Clone(s.records)
		s.records = slices.Clone(s.records[:maxItems])
		if err := s.persistLocked(s.records); err != nil {
			s.records = prev
		}
	}
}

func (s *handoffStore) loadLocked() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var recs []handoffRecord
	if err := json.Unmarshal(raw, &recs); err != nil {
		return err
	}
	slices.SortStableFunc(recs, func(a, b handoffRecord) int {
		if a.UpdatedAt > b.UpdatedAt {
			return -1
		}
		if a.UpdatedAt < b.UpdatedAt {
			return 1
		}
		return 0
	})
	if len(recs) > s.maxItems {
		recs = recs[:s.maxItems]
	}
	s.records = recs
	return nil
}

func (s *handoffStore) persistLocked(recs []handoffRecord) error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create handoff directory: %w", err)
	}
	if recs == nil {
		recs = []handoffRecord{}
	}
	data, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal handoffs: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".handoffs-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp handoff file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp handoff file: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp handoff file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp handoff file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("rename handoff file: %w", err)
	}
	cleanup = false
	return nil
}

func sanitizeHandoffID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxHandoffIDLen))
	prevDash := false
	for i := 0; i < len(raw) && b.Len() < maxHandoffIDLen; i++ {
		ch := raw[i]
		isValid := (ch >= 'a' && ch <= 'z') ||
			(ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == '-'
		if isValid {
			if ch == '-' {
				if prevDash {
					continue
				}
				prevDash = true
			} else {
				prevDash = false
			}
			b.WriteByte(ch)
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), ".-_")
}

func slugifyTitle(title string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(title) {
		if b.Len() >= 32 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func shortRandomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func (s *handoffStore) idExistsLocked(id string) bool {
	for _, r := range s.records {
		if r.ID == id {
			return true
		}
	}
	return false
}

func (s *handoffStore) generateIDLocked(title string, now time.Time) string {
	ts := now.UTC().Format("20060102-150405")
	slug := slugifyTitle(title)
	if slug == "" {
		return ts + "-" + shortRandomHex(3)
	}
	base := ts + "-" + slug
	if !s.idExistsLocked(base) {
		return base
	}
	for range 8 {
		candidate := base + "-" + shortRandomHex(2)
		if !s.idExistsLocked(candidate) {
			return candidate
		}
	}
	return base + "-" + shortRandomHex(4)
}

func normalizeStringList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func cloneHandoff(r handoffRecord) handoffRecord {
	r.Decisions = slices.Clone(r.Decisions)
	r.NextSteps = slices.Clone(r.NextSteps)
	r.Files = slices.Clone(r.Files)
	r.Tags = slices.Clone(r.Tags)
	return r
}

func (s *handoffStore) Save(in handoffInput) (handoffRecord, bool, error) {
	title := strings.TrimSpace(in.Title)
	summary := strings.TrimSpace(in.Summary)
	if title == "" {
		return handoffRecord{}, false, fmt.Errorf("%w: title is required", errHandoffValidation)
	}
	if summary == "" {
		return handoffRecord{}, false, fmt.Errorf("%w: summary is required", errHandoffValidation)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.nowFn().UTC()
	nowStr := now.Format(time.RFC3339)

	id := sanitizeHandoffID(in.ID)
	if id == "" || strings.EqualFold(id, "latest") {
		id = s.generateIDLocked(title, now)
	}

	rec := handoffRecord{
		ID:        id,
		Title:     title,
		Summary:   summary,
		Source:    strings.TrimSpace(in.Source),
		Target:    strings.TrimSpace(in.Target),
		Decisions: normalizeStringList(in.Decisions),
		NextSteps: normalizeStringList(in.NextSteps),
		Files:     normalizeStringList(in.Files),
		Tags:      normalizeStringList(in.Tags),
		Context:   truncateUTF8Bytes(in.Context, maxHandoffContextBytes),
		CreatedAt: nowStr,
		UpdatedAt: nowStr,
	}

	existingIdx := -1
	for i, r := range s.records {
		if r.ID == id {
			existingIdx = i
			rec.CreatedAt = r.CreatedAt
			break
		}
	}

	next := make([]handoffRecord, 0, len(s.records)+1)
	next = append(next, rec)
	for i, r := range s.records {
		if i == existingIdx {
			continue
		}
		next = append(next, r)
	}
	if len(next) > s.maxItems {
		next = next[:s.maxItems]
	}

	if err := s.persistLocked(next); err != nil {
		return handoffRecord{}, false, err
	}
	s.records = next
	if s.path != "" {
		s.note = ""
	}
	return cloneHandoff(rec), existingIdx == -1, nil
}

func matchesHandoffFilter(r handoffRecord, tag, source string) bool {
	if source != "" && !strings.EqualFold(r.Source, source) {
		return false
	}
	if tag != "" {
		found := false
		for _, t := range r.Tags {
			if strings.EqualFold(t, tag) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (s *handoffStore) Get(id, tag, source string) (handoffRecord, bool) {
	id = strings.TrimSpace(id)
	tag = strings.TrimSpace(tag)
	source = strings.TrimSpace(source)
	sanitized := sanitizeHandoffID(id)

	s.mu.RLock()
	defer s.mu.RUnlock()

	if id == "" || strings.EqualFold(id, "latest") {
		for _, r := range s.records {
			if matchesHandoffFilter(r, tag, source) {
				return cloneHandoff(r), true
			}
		}
		return handoffRecord{}, false
	}

	for _, r := range s.records {
		if (r.ID == id || (sanitized != "" && r.ID == sanitized)) && matchesHandoffFilter(r, tag, source) {
			return cloneHandoff(r), true
		}
	}
	return handoffRecord{}, false
}

func makeSummaryPreview(summary string) string {
	collapsed := strings.Join(strings.Fields(summary), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxSummaryPreviewRunes {
		return collapsed
	}
	return string(runes[:maxSummaryPreviewRunes-3]) + "..."
}

func (s *handoffStore) List(tag, source string, limit int) []handoffSummary {
	tag = strings.TrimSpace(tag)
	source = strings.TrimSpace(source)
	if limit <= 0 {
		limit = defaultHandoffListLimit
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]handoffSummary, 0, min(limit, len(s.records)))
	for _, r := range s.records {
		if !matchesHandoffFilter(r, tag, source) {
			continue
		}
		out = append(out, handoffSummary{
			ID:             r.ID,
			Title:          r.Title,
			Source:         r.Source,
			Target:         r.Target,
			Tags:           slices.Clone(r.Tags),
			UpdatedAt:      r.UpdatedAt,
			SummaryPreview: makeSummaryPreview(r.Summary),
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *handoffStore) Delete(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	sanitized := sanitizeHandoffID(id)

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i, r := range s.records {
		if r.ID == id || (sanitized != "" && r.ID == sanitized) {
			idx = i
			break
		}
	}
	if idx == -1 {
		return false, nil
	}
	next := make([]handoffRecord, 0, len(s.records)-1)
	next = append(next, s.records[:idx]...)
	next = append(next, s.records[idx+1:]...)
	if err := s.persistLocked(next); err != nil {
		return false, err
	}
	s.records = next
	return true, nil
}

func (s *handoffStore) ClearAll() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	count := len(s.records)
	if count == 0 {
		return 0, nil
	}
	next := []handoffRecord{}
	if err := s.persistLocked(next); err != nil {
		return 0, err
	}
	s.records = next
	return count, nil
}

func formatHandoffMarkdown(r handoffRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", r.Title)
	fmt.Fprintf(&b, "- **ID:** `%s`\n", r.ID)
	if r.Source != "" {
		fmt.Fprintf(&b, "- **Source:** `%s`\n", r.Source)
	}
	if r.Target != "" {
		fmt.Fprintf(&b, "- **Target:** `%s`\n", r.Target)
	}
	if len(r.Tags) > 0 {
		quoted := make([]string, len(r.Tags))
		for i, t := range r.Tags {
			quoted[i] = "`" + t + "`"
		}
		fmt.Fprintf(&b, "- **Tags:** %s\n", strings.Join(quoted, ", "))
	}
	fmt.Fprintf(&b, "- **Updated:** %s\n", r.UpdatedAt)

	fmt.Fprintf(&b, "\n## Summary\n\n%s\n", r.Summary)

	if len(r.Decisions) > 0 {
		b.WriteString("\n## Decisions\n\n")
		for _, d := range r.Decisions {
			fmt.Fprintf(&b, "- %s\n", d)
		}
	}
	if len(r.NextSteps) > 0 {
		b.WriteString("\n## Next Steps\n\n")
		for _, step := range r.NextSteps {
			fmt.Fprintf(&b, "- [ ] %s\n", step)
		}
	}
	if len(r.Files) > 0 {
		b.WriteString("\n## Files\n\n")
		for _, f := range r.Files {
			fmt.Fprintf(&b, "- `%s`\n", f)
		}
	}
	if strings.TrimSpace(r.Context) != "" {
		fmt.Fprintf(&b, "\n## Context\n\n%s\n", r.Context)
	}
	return b.String()
}
