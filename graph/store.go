package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	nodesFileName     = "nodes.jsonl"
	chainsFileName    = "chains.jsonl"
	sessionsFileName  = "sessions.jsonl"
	coverageFileName  = "coverage.jsonl"
	sourcesFileName   = "sources.json"
	positionsFileName = "positions.json"
	formatFileName    = "format.json"
)

// Store manages the append-only JSONL graph ledgers plus the sources/positions
// JSON files inside one directory. Positions and Revision are layout/metadata
// concerns and are intentionally not gated by format.json; the four ledgers,
// sources.json and format.json are format-guarded.
type Store struct {
	dir      string
	mu       sync.RWMutex
	auditSem chan struct{}
	now      func() time.Time
}

func NewStore(dir string) *Store {
	return &Store{
		dir:      dir,
		auditSem: make(chan struct{}, 1),
		now:      time.Now,
	}
}

func (s *Store) Dir() string { return s.dir }

func (s *Store) lockAudit(ctx context.Context) error {
	select {
	case s.auditSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) unlockAudit() { <-s.auditSem }

func (s *Store) formatPath() string    { return filepath.Join(s.dir, formatFileName) }
func (s *Store) nodesPath() string     { return filepath.Join(s.dir, nodesFileName) }
func (s *Store) chainsPath() string    { return filepath.Join(s.dir, chainsFileName) }
func (s *Store) sessionsPath() string  { return filepath.Join(s.dir, sessionsFileName) }
func (s *Store) coveragePath() string  { return filepath.Join(s.dir, coverageFileName) }
func (s *Store) sourcesPath() string   { return filepath.Join(s.dir, sourcesFileName) }
func (s *Store) positionsPath() string { return filepath.Join(s.dir, positionsFileName) }

func readFormatVersion(dir string) int {
	raw, err := os.ReadFile(filepath.Join(dir, formatFileName))
	if err != nil {
		return 0
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return 0
	}
	f, ok := m["version"].(float64)
	if !ok || math.Trunc(f) != f {
		return 0
	}
	if f >= float64(math.MaxInt32) {
		return math.MaxInt32
	}
	if f <= float64(math.MinInt32) {
		return math.MinInt32
	}
	return int(f)
}

func (s *Store) assertFormatLocked() error {
	if v := readFormatVersion(s.dir); v > CurrentFormatVersion {
		return fmt.Errorf("%w: found %d, supported %d", ErrUnsupportedFormat, v, CurrentFormatVersion)
	}
	return nil
}

func (s *Store) ensureFormat() error {
	if readFormatVersion(s.dir) == CurrentFormatVersion {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	return writeFileAtomic(s.formatPath(), []byte(`{"version":1}`), 0o600)
}

func writeFileAtomic(path string, data []byte, perm fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()
	if err = tmp.Chmod(perm); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmpName, path); err != nil {
		return err
	}
	return nil
}

func (s *Store) appendJSONLineLocked(path string, rec any) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if err := s.ensureFormat(); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func readRawJSONLines(file string) ([][]byte, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return [][]byte{}, nil
		}
		return nil, err
	}
	out := [][]byte{}
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		out = append(out, trimmed)
	}
	return out, nil
}

func decodeObject(line []byte) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil || m == nil {
		return nil
	}
	return m
}

func isStrField(m map[string]any, key string) bool {
	_, ok := m[key].(string)
	return ok
}

func isValidStringArray(v any, minLen int) bool {
	arr, ok := v.([]any)
	if !ok || len(arr) < minLen {
		return false
	}
	for _, item := range arr {
		if _, ok := item.(string); !ok {
			return false
		}
	}
	return true
}

func isValidProvenance(v any) bool {
	arr, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok || !isStrField(m, "chatId") || !isStrField(m, "messageId") {
			return false
		}
	}
	return true
}

func (s *Store) readNodesLocked() ([]GraphNode, error) {
	lines, err := readRawJSONLines(s.nodesPath())
	if err != nil {
		return nil, err
	}
	out := make([]GraphNode, 0, len(lines))
	for _, line := range lines {
		m := decodeObject(line)
		if m == nil || !isStrField(m, "id") || !isStrField(m, "name") || !isStrField(m, "statement") ||
			!isStrField(m, "createdAt") || !isValidStringArray(m["aliases"], 0) || !isValidProvenance(m["provenance"]) {
			continue
		}
		var n GraphNode
		if json.Unmarshal(line, &n) != nil {
			continue
		}
		if n.Aliases == nil {
			n.Aliases = []string{}
		}
		if n.Provenance == nil {
			n.Provenance = []ProvenancePoint{}
		}
		out = append(out, n)
	}
	return out, nil
}

func (s *Store) readChainsLocked() ([]GraphChain, error) {
	lines, err := readRawJSONLines(s.chainsPath())
	if err != nil {
		return nil, err
	}
	out := make([]GraphChain, 0, len(lines))
	for _, line := range lines {
		m := decodeObject(line)
		if m == nil || !isStrField(m, "id") || !isStrField(m, "conclusion") || !isStrField(m, "createdAt") ||
			!isValidStringArray(m["premises"], 1) || !isValidProvenance(m["provenance"]) {
			continue
		}
		var c GraphChain
		if json.Unmarshal(line, &c) != nil {
			continue
		}
		if c.Premises == nil {
			c.Premises = []string{}
		}
		if c.Provenance == nil {
			c.Provenance = []ProvenancePoint{}
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *Store) readCheckpointsLocked() ([]SessionCheckpoint, error) {
	lines, err := readRawJSONLines(s.sessionsPath())
	if err != nil {
		return nil, err
	}
	out := make([]SessionCheckpoint, 0, len(lines))
	for _, line := range lines {
		m := decodeObject(line)
		if m == nil || !isStrField(m, "chatId") || !isStrField(m, "foldedAt") {
			continue
		}
		var cp SessionCheckpoint
		if json.Unmarshal(line, &cp) == nil {
			out = append(out, cp)
		}
	}
	return out, nil
}

func (s *Store) readCoverageLocked() ([]CoverageEntry, error) {
	lines, err := readRawJSONLines(s.coveragePath())
	if err != nil {
		return nil, err
	}
	out := make([]CoverageEntry, 0, len(lines))
	for _, line := range lines {
		m := decodeObject(line)
		if m == nil || !isStrField(m, "chatId") || !isStrField(m, "fp") || !isStrField(m, "foldedAt") {
			continue
		}
		tok, ok := m["tokens"].(float64)
		if !ok || math.Trunc(tok) != tok {
			continue
		}
		var e CoverageEntry
		if json.Unmarshal(line, &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *Store) appendNodeLocked(n GraphNode) error {
	return s.appendJSONLineLocked(s.nodesPath(), n)
}
func (s *Store) appendChainLocked(c GraphChain) error {
	return s.appendJSONLineLocked(s.chainsPath(), c)
}
func (s *Store) appendCheckpointLocked(cp SessionCheckpoint) error {
	return s.appendJSONLineLocked(s.sessionsPath(), cp)
}
func (s *Store) appendCoverageLocked(e CoverageEntry) error {
	return s.appendJSONLineLocked(s.coveragePath(), e)
}

func (s *Store) AppendNode(n GraphNode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.assertFormatLocked(); err != nil {
		return err
	}
	return s.appendNodeLocked(n)
}

func (s *Store) AppendChain(c GraphChain) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.assertFormatLocked(); err != nil {
		return err
	}
	return s.appendChainLocked(c)
}

func (s *Store) AppendCheckpoint(cp SessionCheckpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.assertFormatLocked(); err != nil {
		return err
	}
	return s.appendCheckpointLocked(cp)
}

func (s *Store) AppendCoverage(e CoverageEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.assertFormatLocked(); err != nil {
		return err
	}
	return s.appendCoverageLocked(e)
}

func (s *Store) ReadNodes() ([]GraphNode, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.assertFormatLocked(); err != nil {
		return nil, err
	}
	return s.readNodesLocked()
}

func (s *Store) ReadChains() ([]GraphChain, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.assertFormatLocked(); err != nil {
		return nil, err
	}
	return s.readChainsLocked()
}

func (s *Store) ReadCheckpoints() ([]SessionCheckpoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.assertFormatLocked(); err != nil {
		return nil, err
	}
	return s.readCheckpointsLocked()
}

func (s *Store) ReadCoverage() ([]CoverageEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.assertFormatLocked(); err != nil {
		return nil, err
	}
	return s.readCoverageLocked()
}

func writeJSONLFileAtomic(path string, items []any) error {
	var buf bytes.Buffer
	for _, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return writeFileAtomic(path, buf.Bytes(), 0o600)
}

func (s *Store) cleanupLedgerTemps(file string) {
	for _, pattern := range []string{file + ".tmp-*", filepath.Join(s.dir, "."+filepath.Base(file)+".tmp-*")} {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			_ = os.Remove(m)
		}
	}
}

func (s *Store) rewriteLedgersLocked(r LedgerRewrite) error {
	hasAny := r.Nodes != nil || r.Chains != nil || r.Coverage != nil || r.Checkpoints != nil
	if !hasAny {
		return nil
	}
	if err := s.assertFormatLocked(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if err := s.ensureFormat(); err != nil {
		return err
	}

	type target struct {
		file string
		data any
	}
	var targets []target
	if r.Nodes != nil {
		items := make([]any, 0, len(*r.Nodes))
		for _, v := range *r.Nodes {
			items = append(items, v)
		}
		targets = append(targets, target{s.nodesPath(), items})
	}
	if r.Chains != nil {
		items := make([]any, 0, len(*r.Chains))
		for _, v := range *r.Chains {
			items = append(items, v)
		}
		targets = append(targets, target{s.chainsPath(), items})
	}
	if r.Coverage != nil {
		items := make([]any, 0, len(*r.Coverage))
		for _, v := range *r.Coverage {
			items = append(items, v)
		}
		targets = append(targets, target{s.coveragePath(), items})
	}
	if r.Checkpoints != nil {
		items := make([]any, 0, len(*r.Checkpoints))
		for _, v := range *r.Checkpoints {
			items = append(items, v)
		}
		targets = append(targets, target{s.sessionsPath(), items})
	}

	for _, tg := range targets {
		items, ok := tg.data.([]any)
		if !ok {
			return fmt.Errorf("graph: internal rewrite slice type error")
		}
		if err := writeJSONLFileAtomic(tg.file, items); err != nil {
			return err
		}
		s.cleanupLedgerTemps(tg.file)
	}
	return nil
}

func (s *Store) RewriteLedgers(r LedgerRewrite) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rewriteLedgersLocked(r)
}

func readSourceMapFile(file string) map[string]NotesSource {
	out := map[string]NotesSource{}
	raw, err := os.ReadFile(file)
	if err != nil {
		return out
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return out
	}
	for _, v := range m {
		var src NotesSource
		if json.Unmarshal(v, &src) == nil && src.ID != "" {
			out[src.ID] = src
		}
	}
	return out
}

func (s *Store) UpsertSource(src NotesSource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.assertFormatLocked(); err != nil {
		return err
	}
	all := readSourceMapFile(s.sourcesPath())
	src.ContentFP = ""
	all[src.ID] = src
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if err := s.ensureFormat(); err != nil {
		return err
	}
	return writeFileAtomic(s.sourcesPath(), b, 0o600)
}

func (s *Store) ReadSources() ([]NotesSource, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.assertFormatLocked(); err != nil {
		return nil, err
	}
	m := readSourceMapFile(s.sourcesPath())
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]NotesSource, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out, nil
}

func (s *Store) readPositionsLocked() (map[string]Position, error) {
	out := map[string]Position{}
	raw, err := os.ReadFile(s.positionsPath())
	if err != nil {
		return out, nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || root == nil {
		return out, nil
	}
	pm, ok := root["positions"].(map[string]any)
	if !ok {
		return out, nil
	}
	for id, v := range pm {
		vm, ok := v.(map[string]any)
		if !ok {
			continue
		}
		x, okX := vm["x"].(float64)
		y, okY := vm["y"].(float64)
		if !okX || !okY || math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
			continue
		}
		out[id] = Position{X: x, Y: y}
	}
	return out, nil
}

func (s *Store) ReadPositions() (map[string]Position, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.readPositionsLocked()
}

func (s *Store) writePositionsLocked(p map[string]Position) error {
	if p == nil {
		p = map[string]Position{}
	}
	payload := map[string]any{
		"positions": p,
		"updatedAt": s.now().UTC().Format(time.RFC3339Nano),
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	return writeFileAtomic(s.positionsPath(), b, 0o600)
}

func (s *Store) WritePositions(p map[string]Position) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writePositionsLocked(p)
}

func (s *Store) Revision() int64 {
	var maxMS int64
	files := []string{
		s.nodesPath(),
		s.chainsPath(),
		s.sessionsPath(),
		s.coveragePath(),
		s.positionsPath(),
	}
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			ms := st.ModTime().UnixMilli()
			if ms > maxMS {
				maxMS = ms
			}
		}
	}
	return maxMS
}
