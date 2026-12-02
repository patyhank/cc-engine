package rootcause

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/patyhank/cc-engine/pkg/model"
)

// Defect is one entry of the defect knowledge base (defects.jsonl).
type Defect struct {
	ID           model.ID  `json:"id"`
	Time         time.Time `json:"time"`
	Session      model.ID  `json:"session,omitempty"`
	Project      model.ID  `json:"project,omitempty"`
	Symptom      string    `json:"symptom"`
	FixSummary   string    `json:"fixSummary,omitempty"`
	Cause        string    `json:"cause,omitempty"`
	Mechanism    string    `json:"mechanism,omitempty"`
	WhyPossible  string    `json:"whyPossible,omitempty"`
	WhyNotCaught string    `json:"whyNotCaught,omitempty"`
	Siblings     []string  `json:"siblings,omitempty"`
	Prevention   string    `json:"prevention,omitempty"`
	Files        []string  `json:"files,omitempty"`
	Module       string    `json:"module,omitempty"`
	Tags         []string  `json:"tags,omitempty"`
	Depth        int       `json:"depth"`
	FixKind      string    `json:"fixKind"`            // "root_fix" | "symptom_patch"
	Skeptic      string    `json:"skeptic,omitempty"`  // verdict of the cross-model audit
	Archived     bool      `json:"archived,omitempty"` // hidden from the list and from recurrence matching
}

// Hit is a search result.
type Hit struct {
	Defect  Defect  `json:"defect"`
	Score   float64 `json:"score"`
	Matched int     `json:"matched"` // distinct query terms found
}

// KB is an append-only JSONL store with in-memory BM25 search.
type KB struct {
	mu    sync.Mutex
	path  string
	items []Defect
	loded bool
}

// OpenKB returns a KB persisted at dir/defects.jsonl.
func OpenKB(dir string) *KB { return &KB{path: filepath.Join(dir, "defects.jsonl")} }

func (k *KB) load() {
	if k.loded {
		return
	}
	k.loded = true
	f, err := os.Open(k.path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var d Defect
		if json.Unmarshal(sc.Bytes(), &d) == nil && d.ID != "" {
			k.items = append(k.items, d)
		}
	}
}

// Add appends a defect.
func (k *KB) Add(d Defect) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.load()
	if err := os.MkdirAll(filepath.Dir(k.path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(k.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, _ := json.Marshal(d)
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	k.items = append(k.items, d)
	return nil
}

// Update changes one entry in place and rewrites the file.
func (k *KB) Update(id model.ID, fn func(*Defect)) (Defect, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.load()
	for i := range k.items {
		if k.items[i].ID == id {
			fn(&k.items[i])
			return k.items[i], true, k.rewriteLocked()
		}
	}
	return Defect{}, false, nil
}

// Remove deletes one entry and rewrites the file.
func (k *KB) Remove(id model.ID) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.load()
	for i := range k.items {
		if k.items[i].ID == id {
			k.items = append(k.items[:i:i], k.items[i+1:]...)
			return true, k.rewriteLocked()
		}
	}
	return false, nil
}

// rewriteLocked writes every entry to a temp file and renames it over the KB.
func (k *KB) rewriteLocked() error {
	if err := os.MkdirAll(filepath.Dir(k.path), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, d := range k.items {
		b, _ := json.Marshal(d)
		buf.Write(append(b, '\n'))
	}
	tmp := k.path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, k.path)
}

// All returns a copy of every entry, oldest first.
func (k *KB) All() []Defect {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.load()
	return append([]Defect(nil), k.items...)
}

// CountTag counts entries carrying tag.
func (k *KB) CountTag(tag string) int {
	n := 0
	for _, d := range k.All() {
		for _, t := range d.Tags {
			if strings.EqualFold(t, tag) {
				n++
				break
			}
		}
	}
	return n
}

// Tokenize lower-cases words; CJK text yields unigrams and bigrams.
func Tokenize(s string) []string {
	var out []string
	var word []rune
	var prevCJK rune
	flush := func() {
		if len(word) > 0 {
			w := string(word)
			if len(w) > 1 && !stopwords[w] {
				out = append(out, w)
			}
			word = word[:0]
		}
	}
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r):
			flush()
			out = append(out, string(r))
			if prevCJK != 0 {
				out = append(out, string([]rune{prevCJK, r}))
			}
			prevCJK = r
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			prevCJK = 0
			word = append(word, unicode.ToLower(r))
		default:
			prevCJK = 0
			flush()
		}
	}
	flush()
	return out
}

var stopwords = map[string]bool{"the": true, "is": true, "in": true, "of": true, "to": true, "and": true, "an": true, "it": true, "on": true, "for": true, "when": true, "with": true}

func (d Defect) docTokens() []string {
	var t []string
	rep := func(s string, n int) {
		tk := Tokenize(s)
		for i := 0; i < n; i++ {
			t = append(t, tk...)
		}
	}
	rep(d.Symptom, 2)
	rep(d.Cause, 2)
	rep(d.Mechanism, 1)
	rep(d.WhyPossible, 1)
	rep(d.WhyNotCaught, 1)
	rep(d.FixSummary, 1)
	rep(d.Prevention, 1)
	rep(strings.Join(d.Tags, " "), 3)
	rep(d.Module, 2)
	rep(strings.Join(d.Files, " "), 1)
	return t
}

// Search ranks entries against query with BM25 (k1=1.2, b=0.75) over the
// symptom/cause/mechanism/tag/file fields. Entries with no matching term are
// dropped.
func (k *KB) Search(query string, limit int) []Hit {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.load()
	live := make([]Defect, 0, len(k.items))
	for _, d := range k.items {
		if !d.Archived {
			live = append(live, d)
		}
	}
	return bm25(live, query, limit)
}

func bm25(items []Defect, query string, limit int) []Hit {
	q := Tokenize(query)
	if len(q) == 0 || len(items) == 0 {
		return nil
	}
	seen := map[string]bool{}
	uq := q[:0:0]
	for _, t := range q {
		if !seen[t] {
			seen[t] = true
			uq = append(uq, t)
		}
	}
	docs := make([]map[string]int, len(items))
	lens := make([]int, len(items))
	df := map[string]int{}
	total := 0
	for i, d := range items {
		tf := map[string]int{}
		toks := d.docTokens()
		for _, t := range toks {
			tf[t]++
		}
		for t := range tf {
			df[t]++
		}
		docs[i], lens[i] = tf, len(toks)
		total += len(toks)
	}
	avg := float64(total) / float64(len(items))
	if avg == 0 {
		avg = 1
	}
	const k1, b = 1.2, 0.75
	n := float64(len(items))
	var hits []Hit
	for i, d := range items {
		var score float64
		matched := 0
		for _, t := range uq {
			f := float64(docs[i][t])
			if f == 0 {
				continue
			}
			matched++
			idf := math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5))
			score += idf * f * (k1 + 1) / (f + k1*(1-b+b*float64(lens[i])/avg))
		}
		if matched > 0 {
			hits = append(hits, Hit{Defect: d, Score: score, Matched: matched})
		}
	}
	sort.SliceStable(hits, func(a, c int) bool { return hits[a].Score > hits[c].Score })
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}
