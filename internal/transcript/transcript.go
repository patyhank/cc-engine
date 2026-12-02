// Package transcript turns each agent's transcript/stream format into
// model.OutputItem (the 輸出 pane) and implements core.Output.
//
// Supported sources (read-only, never written to):
//
//	claude    ~/.claude/projects/**/<session>.jsonl
//	codex     ~/.codex/sessions/**/rollout-*.jsonl   (.zst archives are not supported)
//	grok      ~/.grok/sessions/<cwd>/<id>/chat_history.jsonl
//	opencode  storage/message/<session> directory, or an "opencode export" JSON file
//	agy       best-effort generic JSONL (role/text); its native store is not parseable
//
// JSONL sources are tailed incrementally: the byte offset of the last fully
// consumed line is remembered per (session, path), so repeated Ingest calls
// only parse what was appended. Every item that enters the store is also
// published as an EvOutput event on the injected bus.
//
// OWNER: agent "web".
package transcript

import (
	"bufio"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/pkg/model"
)

// DefaultCap is the number of items kept per session.
const DefaultCap = 500

// ErrUnsupported is returned by Ingest for a source this package cannot read.
var ErrUnsupported = errors.New("transcript: unsupported transcript source")

// lineParser is a stateful converter for one JSONL file.
type lineParser interface {
	// ParseLine converts one complete line. It may return items with an
	// already-set ID to replace an earlier item (e.g. a tool status update).
	ParseLine(line []byte) []model.OutputItem
}

type tail struct {
	offset int64
	parser lineParser
	// snapshot sources: key -> fingerprint of what was last emitted
	seen map[string]string
}

type tailKey struct {
	session model.ID
	path    string
	agent   model.AgentID
}

// Store implements core.Output.
type Store struct {
	mu    sync.Mutex
	bus   core.Bus
	cap   int
	now   core.Clock
	rings map[model.ID][]model.OutputItem
	tails map[tailKey]*tail
}

var _ core.Output = (*Store)(nil)

// Option configures a Store.
type Option func(*Store)

// WithCap sets the per-session ring size.
func WithCap(n int) Option {
	return func(s *Store) {
		if n > 0 {
			s.cap = n
		}
	}
}

// WithClock injects the clock used for items without their own timestamp.
func WithClock(c core.Clock) Option { return func(s *Store) { s.now = c } }

// New creates a Store. bus may be nil (no events are published).
func New(bus core.Bus, opts ...Option) *Store {
	s := &Store{
		bus: bus, cap: DefaultCap, now: time.Now,
		rings: map[model.ID][]model.OutputItem{},
		tails: map[tailKey]*tail{},
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Append adds (or, when the ID already exists, replaces) an item and
// publishes it. Other packages use it for handoff cards, artifact chips and
// extension notices.
func (s *Store) Append(item model.OutputItem) {
	s.mu.Lock()
	item = s.fill(item)
	s.put(item)
	s.mu.Unlock()
	s.publish([]model.OutputItem{item})
}

// List returns the newest limit items of a session, oldest first (limit <= 0: all).
func (s *Store) List(session model.ID, limit int) []model.OutputItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rings[session]
	if limit > 0 && len(r) > limit {
		r = r[len(r)-limit:]
	}
	out := make([]model.OutputItem, len(r))
	copy(out, r)
	return out
}

// Forget drops a session's items and tail offsets (call when a session ends for good).
func (s *Store) Forget(session model.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rings, session)
	for k := range s.tails {
		if k.session == session {
			delete(s.tails, k)
		}
	}
}

// Ingest reads entries appended to the agent's transcript since the last call.
func (s *Store) Ingest(session model.ID, agent model.AgentID, path string) error {
	if path == "" {
		return errors.New("transcript: empty path")
	}
	kind, err := sourceKind(agent, path)
	if err != nil {
		return err
	}
	var items []model.OutputItem
	s.mu.Lock()
	key := tailKey{session, path, agent}
	t := s.tails[key]
	if t == nil {
		t = &tail{seen: map[string]string{}}
		if kind == srcLines {
			t.parser = newLineParser(agent, s.now)
		}
		s.tails[key] = t
	}
	s.mu.Unlock()

	if kind == srcLines {
		items, err = s.readLines(t, agent, path)
	} else {
		items, err = s.readSnapshot(t, agent, path)
	}
	s.mu.Lock()
	for i := range items {
		items[i] = s.fill(items[i])
		items[i].Session = session
		s.put(items[i])
	}
	s.mu.Unlock()
	if len(items) > s.cap {
		items = items[len(items)-s.cap:]
	}
	s.publish(items)
	return err
}

type srcKind int

const (
	srcLines srcKind = iota
	srcSnapshot
)

func sourceKind(agent model.AgentID, path string) (srcKind, error) {
	low := strings.ToLower(path)
	if strings.HasSuffix(low, ".zst") || strings.HasSuffix(low, ".gz") {
		return 0, fmt.Errorf("%w: compressed archive %s", ErrUnsupported, path)
	}
	switch agent {
	case model.AgentClaude, model.AgentCodex, model.AgentGrok:
		return srcLines, nil
	case model.AgentOpenCode:
		if strings.HasSuffix(low, ".jsonl") {
			return srcLines, nil
		}
		return srcSnapshot, nil
	case model.AgentAgy:
		if strings.HasSuffix(low, ".jsonl") {
			return srcLines, nil
		}
		return 0, fmt.Errorf("%w: agy keeps conversations in a binary store", ErrUnsupported)
	}
	return 0, fmt.Errorf("%w: agent %q", ErrUnsupported, agent)
}

func newLineParser(agent model.AgentID, now core.Clock) lineParser {
	switch agent {
	case model.AgentClaude:
		return newClaudeParser(now)
	case model.AgentCodex:
		return newCodexParser(now)
	case model.AgentGrok:
		return newGrokParser(now)
	}
	return newGenericParser(now)
}

// readLines consumes complete new lines of a JSONL file.
func (s *Store) readLines(t *tail, agent model.AgentID, path string) ([]model.OutputItem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if st.Size() < t.offset { // rotated or truncated: start over
		t.offset = 0
		t.parser = newLineParser(agent, s.now)
	}
	off := t.offset
	p := t.parser
	s.mu.Unlock()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	r := bufio.NewReaderSize(f, 256<<10)
	var items []model.OutputItem
	consumed := off
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // EOF: a partial last line stays unconsumed
			break
		}
		consumed += int64(len(line))
		line = trimLine(line)
		if len(line) == 0 {
			continue
		}
		items = append(items, p.ParseLine(line)...)
	}
	s.mu.Lock()
	t.offset = consumed
	s.mu.Unlock()
	return items, nil
}

func trimLine(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

// keyed is an item from a snapshot source with a stable identity.
type keyed struct {
	key  string
	item model.OutputItem
}

func (s *Store) readSnapshot(t *tail, agent model.AgentID, path string) ([]model.OutputItem, error) {
	ks, err := readOpenCode(path, s.now)
	if err != nil {
		return nil, err
	}
	var out []model.OutputItem
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range ks {
		fp := k.item.Text
		if k.item.Tool != nil {
			fp = k.item.Tool.Summary + "|" + k.item.Tool.Status
		}
		if t.seen[k.key] == fp {
			continue
		}
		t.seen[k.key] = fp
		k.item.ID = stableID(k.key)
		out = append(out, k.item)
	}
	return out, nil
}

func stableID(key string) model.ID {
	h := sha1.Sum([]byte(key))
	return model.ID("o-" + hex.EncodeToString(h[:6]))
}

// fill defaults ID and Time. Caller holds s.mu.
func (s *Store) fill(it model.OutputItem) model.OutputItem {
	if it.ID == "" {
		it.ID = model.NewID("o")
	}
	if it.Time.IsZero() {
		it.Time = s.now()
	}
	return it
}

// put inserts or replaces by ID in the item's session ring. Caller holds s.mu.
func (s *Store) put(it model.OutputItem) {
	r := s.rings[it.Session]
	for i := len(r) - 1; i >= 0 && i >= len(r)-64; i-- {
		if r[i].ID == it.ID {
			r[i] = it
			return
		}
	}
	r = append(r, it)
	if len(r) > s.cap {
		r = append(r[:0:0], r[len(r)-s.cap:]...)
	}
	s.rings[it.Session] = r
}

func (s *Store) publish(items []model.OutputItem) {
	if s.bus == nil {
		return
	}
	for _, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			continue
		}
		s.bus.Publish(model.Event{
			Kind: model.EvOutput, Session: it.Session, Source: "transcript",
			Time: it.Time, Data: b,
		})
	}
}
