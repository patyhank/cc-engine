package skills

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

// PluginName is the name of the generated Claude plugin; skills are invoked as
// "cce-skills:<name>".
const PluginName = "cce-skills"

// Meta is library/<name>/meta.json.
type Meta struct {
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Version       int       `json:"version"`
	Created       time.Time `json:"created"`
	Updated       time.Time `json:"updated"`
	Source        model.ID  `json:"source,omitempty"` // candidate that created it
	ReflectedAt   time.Time `json:"reflectedAt,omitempty"`
	Archived      bool      `json:"archived,omitempty"`
	ArchivedAt    time.Time `json:"archivedAt,omitempty"`
	ArchiveReason string    `json:"archiveReason,omitempty"`
}

// Evidence backs a candidate: where the procedure was seen.
type Evidence struct {
	Session model.ID  `json:"session,omitempty"`
	Source  string    `json:"source,omitempty"` // queue entry id / task id
	Snippet string    `json:"snippet"`
	Time    time.Time `json:"time"`
}

// Candidate kinds and statuses.
const (
	KindNew      = "new"
	KindRevision = "revision"

	StatusPending  = "pending"
	StatusAdopted  = "adopted"
	StatusRejected = "rejected"
)

// Candidate is a proposed new skill or a revision of an existing one.
type Candidate struct {
	ID          model.ID   `json:"id"`
	Kind        string     `json:"kind"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Body        string     `json:"body"` // markdown without frontmatter
	Evidence    []Evidence `json:"evidence"`
	Status      string     `json:"status"`
	Created     time.Time  `json:"created"`
	Decided     time.Time  `json:"decided,omitempty"`
	DecidedBy   string     `json:"decidedBy,omitempty"` // review | bypass | user
	BaseVersion int        `json:"baseVersion,omitempty"`
	Diff        string     `json:"diff,omitempty"` // revision: line diff against the live version
	Reason      string     `json:"reason,omitempty"`
	Warnings    []string   `json:"warnings,omitempty"`
}

// UsageEvent types.
const (
	UseInvoke    = "use"
	UseHelpful   = "helpful"
	UseUnhelpful = "unhelpful"
	UseCorrect   = "correction"
)

// UsageEvent is one line of usage.jsonl.
type UsageEvent struct {
	Time    time.Time `json:"time"`
	Skill   string    `json:"skill"`
	Session model.ID  `json:"session,omitempty"`
	Type    string    `json:"type"`
	Note    string    `json:"note,omitempty"`
}

// QueueEntry is one pending collection item (queue.jsonl).
type QueueEntry struct {
	ID         string    `json:"id"`
	Time       time.Time `json:"time"`
	Session    model.ID  `json:"session,omitempty"`
	Transcript string    `json:"transcript,omitempty"`
	Task       model.ID  `json:"task,omitempty"`
	Title      string    `json:"title,omitempty"`
	Goal       string    `json:"goal,omitempty"`
	Result     string    `json:"result,omitempty"`
	Source     string    `json:"source"` // hook:Stop | task | defect
	Attempts   int       `json:"attempts,omitempty"`
}

// Library is the on-disk skill store under an extension's Storage().
//
//	library/<name>/{SKILL.md,meta.json,history/vN.md}
//	archive/<name>/...        (archived, never deleted)
//	candidates/<id>.json
//	plugin/.claude-plugin/plugin.json + plugin/skills/<name>/SKILL.md
//	queue.jsonl usage.jsonl CHANGELOG.md
type Library struct {
	mu   sync.Mutex
	root string
	now  func() time.Time
}

// OpenLibrary opens (and lazily creates) a library rooted at root.
func OpenLibrary(root string) *Library { return &Library{root: root, now: time.Now} }

// PluginDirFor returns the plugin directory for a storage root.
func PluginDirFor(root string) string { return filepath.Join(root, "plugin") }

var nameRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidName reports whether name is a legal skill name.
func ValidName(name string) bool { return len(name) <= 64 && nameRe.MatchString(name) }

func (l *Library) p(parts ...string) string {
	return filepath.Join(append([]string{l.root}, parts...)...)
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	var err error
	for i := 0; i < 8; i++ { // Windows can transiently deny a rename (AV/indexer)
		if err = os.Rename(tmp, path); err == nil {
			return nil
		}
		time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
	}
	return err
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, b)
}

func appendLine(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, _ := json.Marshal(v)
	_, err = f.Write(append(b, '\n'))
	return err
}

func readLines[T any](path string) []T {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var v T
		if json.Unmarshal(sc.Bytes(), &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

// ---------------------------------------------------------------- SKILL.md

var plainYAML = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ,.()/_-]*$`)

func yamlString(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if plainYAML.MatchString(s) {
		return s
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(buf.String())
}

// Content builds SKILL.md (frontmatter name/description + body).
func Content(name, description, body string) string {
	return "---\nname: " + name + "\ndescription: " + yamlString(description) + "\n---\n\n" + strings.TrimSpace(body) + "\n"
}

// ParseContent splits a SKILL.md into frontmatter fields and body.
func ParseContent(s string) (name, description, body string, err error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return "", "", "", fmt.Errorf("missing frontmatter")
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", "", "", fmt.Errorf("unterminated frontmatter")
	}
	for _, line := range strings.Split(rest[:end], "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, "\"") {
			var u string
			if json.Unmarshal([]byte(v), &u) == nil {
				v = u
			}
		}
		switch strings.TrimSpace(k) {
		case "name":
			name = v
		case "description":
			description = v
		}
	}
	body = strings.TrimSpace(strings.TrimPrefix(rest[end+4:], "\n"))
	if name == "" || description == "" {
		return "", "", "", fmt.Errorf("frontmatter needs name and description")
	}
	return name, description, body, nil
}

// ---------------------------------------------------------------- candidates

// Edit overrides parts of a candidate when the user adopts it.
type Edit struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Body        string `json:"body,omitempty"`
}

func (l *Library) candPath(id model.ID) string { return l.p("candidates", string(id)+".json") }

func (l *Library) loadCand(id model.ID) (Candidate, error) {
	b, err := os.ReadFile(l.candPath(id))
	if err != nil {
		return Candidate{}, fmt.Errorf("candidate %s not found", id)
	}
	var c Candidate
	return c, json.Unmarshal(b, &c)
}

// Candidates lists candidates with the given status ("" = all), newest first.
func (l *Library) Candidates(status string) []Candidate {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.candidates(status)
}

func (l *Library) candidates(status string) []Candidate {
	ents, _ := os.ReadDir(l.p("candidates"))
	var out []Candidate
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		c, err := l.loadCand(model.ID(strings.TrimSuffix(e.Name(), ".json")))
		if err == nil && (status == "" || c.Status == status) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}

// AddCandidate stores a candidate. Content with scan issues is refused (and
// logged to the changelog). A new candidate with the same name as a pending one
// merges its evidence instead (distinct sessions/sources only). It returns the
// stored candidate.
func (l *Library) AddCandidate(c Candidate) (Candidate, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c.Name = strings.TrimSpace(c.Name)
	c.Description = strings.TrimSpace(c.Description)
	if !ValidName(c.Name) {
		return Candidate{}, fmt.Errorf("invalid skill name %q (use lowercase-kebab-case)", c.Name)
	}
	if c.Description == "" || strings.TrimSpace(c.Body) == "" {
		return Candidate{}, fmt.Errorf("description and body are required")
	}
	if len(c.Description) > 1024 {
		return Candidate{}, fmt.Errorf("description too long")
	}
	if c.Kind == "" {
		c.Kind = KindNew
	}
	if issues := Scan(c.Name + "\n" + c.Description + "\n" + c.Body); len(issues) > 0 {
		l.changelog(fmt.Sprintf("rejected by scan: %s (%s)", c.Name, ScanMessage(issues)))
		return Candidate{}, fmt.Errorf("safety scan failed: %s", ScanMessage(issues))
	}
	now := l.now()
	switch c.Kind {
	case KindNew:
		if _, err := os.Stat(l.p("library", c.Name, "SKILL.md")); err == nil {
			return Candidate{}, fmt.Errorf("skill %q already exists", c.Name)
		}
		for _, p := range l.candidates(StatusPending) {
			if p.Kind == KindNew && p.Name == c.Name {
				p.Evidence = mergeEvidence(p.Evidence, c.Evidence)
				p.Body, p.Description = c.Body, c.Description
				return p, writeJSON(l.candPath(p.ID), p)
			}
		}
	case KindRevision:
		cur, err := os.ReadFile(l.p("library", c.Name, "SKILL.md"))
		if err != nil {
			return Candidate{}, fmt.Errorf("skill %q not in library", c.Name)
		}
		var m Meta
		l.readMeta(c.Name, &m)
		c.BaseVersion = m.Version
		c.Diff = LineDiff(string(cur), Content(c.Name, c.Description, c.Body))
		if !hasChange(c.Diff) {
			return Candidate{}, fmt.Errorf("revision changes nothing")
		}
		for _, p := range l.candidates(StatusPending) {
			if p.Kind == KindRevision && p.Name == c.Name {
				return Candidate{}, fmt.Errorf("a revision of %q is already pending", c.Name)
			}
		}
	default:
		return Candidate{}, fmt.Errorf("unknown kind %q", c.Kind)
	}
	c.ID, c.Status, c.Created = model.NewID("c"), StatusPending, now
	return c, writeJSON(l.candPath(c.ID), c)
}

func hasChange(diff string) bool {
	for _, ln := range strings.Split(diff, "\n") {
		if strings.HasPrefix(ln, "+") || strings.HasPrefix(ln, "-") {
			return true
		}
	}
	return false
}

func mergeEvidence(a, b []Evidence) []Evidence {
	seen := map[string]bool{}
	for _, e := range a {
		seen[evKey(e)] = true
	}
	for _, e := range b {
		if k := evKey(e); k == "" || !seen[k] {
			seen[k] = true
			a = append(a, e)
		}
	}
	return a
}

// evKey identifies where evidence came from: the session if known, else the source.
func evKey(e Evidence) string {
	if e.Session != "" {
		return "s:" + string(e.Session)
	}
	if e.Source != "" {
		return "src:" + e.Source
	}
	return ""
}

// DistinctEvidence counts evidence entries from distinct sessions/sources.
func (c Candidate) DistinctEvidence() int {
	seen := map[string]bool{}
	for i, e := range c.Evidence {
		k := evKey(e)
		if k == "" {
			k = "#" + strconv.Itoa(i)
		}
		seen[k] = true
	}
	return len(seen)
}

// Reject marks a candidate rejected.
func (l *Library) Reject(id model.ID, reason, by string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, err := l.loadCand(id)
	if err != nil {
		return err
	}
	if c.Status != StatusPending {
		return fmt.Errorf("candidate %s is %s", id, c.Status)
	}
	c.Status, c.Decided, c.DecidedBy = StatusRejected, l.now(), by
	if reason != "" {
		c.Reason = reason
	}
	l.changelog(fmt.Sprintf("rejected %s %s (%s)", c.Kind, c.Name, by))
	return writeJSON(l.candPath(id), c)
}

// Adopt installs a pending candidate (new skill, or new version of an existing
// one), optionally with user edits; by is "review", "bypass" or "user".
func (l *Library) Adopt(id model.ID, edit *Edit, by string) (Meta, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, err := l.loadCand(id)
	if err != nil {
		return Meta{}, err
	}
	if c.Status != StatusPending {
		return Meta{}, fmt.Errorf("candidate %s is %s", id, c.Status)
	}
	name, desc, body := c.Name, c.Description, c.Body
	if edit != nil {
		if edit.Name != "" && c.Kind == KindNew {
			name = edit.Name
		}
		if edit.Description != "" {
			desc = edit.Description
		}
		if edit.Body != "" {
			body = edit.Body
		}
	}
	if !ValidName(name) {
		return Meta{}, fmt.Errorf("invalid skill name %q", name)
	}
	if issues := Scan(name + "\n" + desc + "\n" + body); len(issues) > 0 {
		return Meta{}, fmt.Errorf("safety scan failed: %s", ScanMessage(issues))
	}
	m, err := l.install(name, desc, body, c.ID, c.Kind == KindRevision)
	if err != nil {
		return Meta{}, err
	}
	c.Status, c.Decided, c.DecidedBy = StatusAdopted, l.now(), by
	if err := writeJSON(l.candPath(id), c); err != nil {
		return Meta{}, err
	}
	l.changelog(fmt.Sprintf("adopted %s %s v%d (%s)", c.Kind, name, m.Version, by))
	_, _, err = l.rebuildPlugin()
	return m, err
}

// install writes a new skill or bumps an existing one, keeping history.
func (l *Library) install(name, desc, body string, src model.ID, revision bool) (Meta, error) {
	dir := l.p("library", name)
	var m Meta
	cur, curErr := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if revision {
		if curErr != nil {
			return Meta{}, fmt.Errorf("skill %q not in library", name)
		}
		l.readMeta(name, &m)
		if err := writeFile(filepath.Join(dir, "history", fmt.Sprintf("v%d.md", m.Version)), cur); err != nil {
			return Meta{}, err
		}
		m.Version++
	} else {
		if curErr == nil {
			return Meta{}, fmt.Errorf("skill %q already exists", name)
		}
		m = Meta{Name: name, Version: 1, Created: l.now()}
	}
	m.Description, m.Updated, m.Source = desc, l.now(), src
	if err := writeFile(filepath.Join(dir, "SKILL.md"), []byte(Content(name, desc, body))); err != nil {
		return Meta{}, err
	}
	return m, writeJSON(filepath.Join(dir, "meta.json"), m)
}

func (l *Library) readMeta(name string, m *Meta) {
	for _, base := range []string{"library", "archive"} {
		if b, err := os.ReadFile(l.p(base, name, "meta.json")); err == nil {
			_ = json.Unmarshal(b, m)
			return
		}
	}
}

// Rollback restores an earlier version as a new version.
func (l *Library) Rollback(name string, version int) (Meta, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	old, err := os.ReadFile(l.p("library", name, "history", fmt.Sprintf("v%d.md", version)))
	if err != nil {
		return Meta{}, fmt.Errorf("version %d of %q not found", version, name)
	}
	_, desc, body, err := ParseContent(string(old))
	if err != nil {
		return Meta{}, err
	}
	m, err := l.install(name, desc, body, "", true)
	if err != nil {
		return Meta{}, err
	}
	l.changelog(fmt.Sprintf("rolled back %s to v%d as v%d", name, version, m.Version))
	_, _, err = l.rebuildPlugin()
	return m, err
}

// Archive moves a skill out of the live set (never deletes it).
func (l *Library) Archive(name, reason string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	src, dst := l.p("library", name), l.p("archive", name)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("skill %q not in library", name)
	}
	var m Meta
	l.readMeta(name, &m)
	m.Archived, m.ArchivedAt, m.ArchiveReason = true, l.now(), reason
	if err := writeJSON(filepath.Join(src, "meta.json"), m); err != nil {
		return err
	}
	_ = os.RemoveAll(dst)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	l.changelog(fmt.Sprintf("archived %s (%s)", name, reason))
	_, _, err := l.rebuildPlugin()
	return err
}

// Restore brings an archived skill back.
func (l *Library) Restore(name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	src, dst := l.p("archive", name), l.p("library", name)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("skill %q not archived", name)
	}
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("skill %q already live", name)
	}
	var m Meta
	l.readMeta(name, &m)
	m.Archived, m.ArchiveReason, m.Updated = false, "", l.now()
	if err := writeJSON(filepath.Join(src, "meta.json"), m); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	l.changelog("restored " + name)
	_, _, err := l.rebuildPlugin()
	return err
}

func (l *Library) list(base string) []Meta {
	ents, _ := os.ReadDir(l.p(base))
	var out []Meta
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		var m Meta
		if b, err := os.ReadFile(l.p(base, e.Name(), "meta.json")); err == nil && json.Unmarshal(b, &m) == nil && m.Name != "" {
			out = append(out, m)
		}
	}
	return out
}

// Skills lists live skills; Archived lists archived ones.
func (l *Library) Skills() []Meta {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.list("library")
}

func (l *Library) Archived() []Meta {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.list("archive")
}

// Content returns the live (or archived) SKILL.md text.
func (l *Library) Content(name string) (string, error) {
	for _, base := range []string{"library", "archive"} {
		if b, err := os.ReadFile(l.p(base, name, "SKILL.md")); err == nil {
			return string(b), nil
		}
	}
	return "", fmt.Errorf("skill %q not found", name)
}

// SetReflected records the reflection time of a live skill.
func (l *Library) SetReflected(name string, t time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var m Meta
	l.readMeta(name, &m)
	if m.Name == "" {
		return
	}
	m.ReflectedAt = t
	_ = writeJSON(l.p("library", name, "meta.json"), m)
}

// ---------------------------------------------------------------- plugin dir

// RebuildPlugin regenerates the plugin directory from the live skills and
// returns its path and the number of skills.
func (l *Library) RebuildPlugin() (string, int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rebuildPlugin()
}

func (l *Library) rebuildPlugin() (string, int, error) {
	dir := PluginDirFor(l.root)
	metas := l.list("library")
	manifest := map[string]any{
		"name": PluginName, "version": "0.1." + strconv.Itoa(len(metas)),
		"description": "Skills learned by cc-engine (generated; do not edit)",
	}
	if err := writeJSON(filepath.Join(dir, ".claude-plugin", "plugin.json"), manifest); err != nil {
		return dir, 0, err
	}
	live := map[string]bool{}
	for _, m := range metas {
		b, err := os.ReadFile(l.p("library", m.Name, "SKILL.md"))
		if err != nil {
			continue
		}
		live[m.Name] = true
		if err := writeFile(filepath.Join(dir, "skills", m.Name, "SKILL.md"), b); err != nil {
			return dir, 0, err
		}
	}
	if ents, err := os.ReadDir(filepath.Join(dir, "skills")); err == nil {
		for _, e := range ents {
			if !live[e.Name()] {
				_ = os.RemoveAll(filepath.Join(dir, "skills", e.Name()))
			}
		}
	}
	return dir, len(live), nil
}

// ---------------------------------------------------------------- changelog / usage / queue

func (l *Library) changelog(line string) {
	f, err := os.OpenFile(l.p("CHANGELOG.md"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		_ = os.MkdirAll(l.root, 0o755)
		if f, err = os.OpenFile(l.p("CHANGELOG.md"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err != nil {
			return
		}
	}
	defer f.Close()
	fmt.Fprintf(f, "- %s %s\n", l.now().Format("2006-01-02 15:04"), line)
}

// Changelog returns CHANGELOG.md.
func (l *Library) Changelog() string {
	b, _ := os.ReadFile(l.p("CHANGELOG.md"))
	return string(b)
}

// RecordUsage appends a usage event.
func (l *Library) RecordUsage(ev UsageEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ev.Time.IsZero() {
		ev.Time = l.now()
	}
	return appendLine(l.p("usage.jsonl"), ev)
}

// Usage returns every usage event.
func (l *Library) Usage() []UsageEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return readLines[UsageEvent](l.p("usage.jsonl"))
}

// Enqueue adds a collection entry; a later entry for the same session replaces
// the earlier unprocessed one (Stop fires every turn).
func (l *Library) Enqueue(q QueueEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if q.Time.IsZero() {
		q.Time = l.now()
	}
	all := readLines[QueueEntry](l.p("queue.jsonl"))
	replaced := false
	for i, e := range all {
		if (q.Session != "" && e.Session == q.Session && e.Task == q.Task) || (q.Task != "" && e.Task == q.Task) {
			q.ID, q.Attempts = e.ID, e.Attempts
			all[i], replaced = q, true
			break
		}
	}
	if !replaced {
		if q.ID == "" {
			q.ID = string(model.NewID("q"))
		}
		all = append(all, q)
	}
	return l.writeQueue(all)
}

func (l *Library) writeQueue(all []QueueEntry) error {
	var buf bytes.Buffer
	for _, e := range all {
		b, _ := json.Marshal(e)
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return writeFile(l.p("queue.jsonl"), buf.Bytes())
}

// Queue returns the pending entries, oldest first.
func (l *Library) Queue() []QueueEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return readLines[QueueEntry](l.p("queue.jsonl"))
}

// Settle removes processed entries (by id) from the queue and bumps Attempts
// of the retry entries; entries over maxAttempts are dropped.
func (l *Library) Settle(done []string, retry []string, maxAttempts int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	drop, again := map[string]bool{}, map[string]bool{}
	for _, d := range done {
		drop[d] = true
	}
	for _, r := range retry {
		again[r] = true
	}
	var keep []QueueEntry
	for _, e := range readLines[QueueEntry](l.p("queue.jsonl")) {
		if drop[e.ID] {
			continue
		}
		if again[e.ID] {
			e.Attempts++
			if e.Attempts >= maxAttempts {
				continue
			}
		}
		keep = append(keep, e)
	}
	_ = l.writeQueue(keep)
}
