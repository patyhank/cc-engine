package rootcause

import (
	"path/filepath"
	"strings"

	"github.com/patyhank/cc-engine/pkg/model"
)

// projectOf resolves which project an item belongs to: the id stored on it,
// else the project of its session, else the project whose folder contains one
// of its (absolute) files. Empty when none of these is known.
func (e *Ext) projectOf(stored, session model.ID, files []string) model.ID {
	if stored != "" {
		return stored
	}
	h := e.host
	if h == nil {
		return ""
	}
	if session != "" {
		if s, ok := h.Sessions().Get(session); ok && s.Project != "" {
			return s.Project
		}
	}
	for _, f := range files {
		if !filepath.IsAbs(f) {
			continue
		}
		for _, p := range h.Projects().List() {
			for _, fo := range p.Folders {
				if fo.Path != "" && underDir(f, fo.Path) {
					return p.ID
				}
			}
		}
	}
	return ""
}

func underDir(file, dir string) bool {
	f := strings.ToLower(filepath.Clean(file))
	d := strings.ToLower(filepath.Clean(dir))
	return f == d || strings.HasPrefix(f, strings.TrimSuffix(d, string(filepath.Separator))+string(filepath.Separator))
}

// similarSymptom guards recurrence reminders against BM25 matches made of
// common single CJK characters: the prompt must share enough multi-character
// terms (CJK bigrams, whole words) with the old defect's symptom and cause.
func similarSymptom(prompt string, d Defect) bool {
	terms := func(s string) map[string]bool {
		m := map[string]bool{}
		for _, t := range Tokenize(s) {
			if len([]rune(t)) > 1 {
				m[t] = true
			}
		}
		return m
	}
	q := terms(prompt)
	old := terms(d.Symptom + " " + d.Cause)
	if len(q) == 0 || len(old) == 0 {
		return false
	}
	shared := 0
	for t := range q {
		if old[t] {
			shared++
		}
	}
	sym := terms(d.Symptom)
	need := (len(sym) + 3) / 4 // a quarter of the old symptom's terms
	if need < 3 {
		need = 3
	}
	return shared >= need
}

// projectSearch searches the knowledge base within the caller's project only.
// With no known project it searches everything (agent search tool), callers
// that must not mix projects check projectOf themselves.
func (e *Ext) projectSearch(caller model.ID, query string, limit int) []Hit {
	return e.filterHits(scopeFilter{Project: e.projectOf("", caller, nil)}, e.Search(query, limit))
}

// scopeFilter is the panel's "目前專案 / 全部專案" choice. An empty project
// (or scope "all") shows everything; otherwise only items of that project.
type scopeFilter struct {
	Project model.ID `json:"project"`
	Scope   string   `json:"scope"`
}

func (f scopeFilter) all() bool { return f.Project == "" || f.Scope == "all" }

func (e *Ext) filterReminders(f scopeFilter, rs []Reminder) []Reminder {
	if f.all() {
		return rs
	}
	out := rs[:0:0]
	for _, r := range rs {
		files := make([]string, 0, len(r.Findings))
		for _, x := range r.Findings {
			files = append(files, x.File)
		}
		if e.projectOf(r.Project, r.Session, files) == f.Project {
			out = append(out, r)
		}
	}
	return out
}

func (e *Ext) defectProject(d Defect) model.ID { return e.projectOf(d.Project, d.Session, d.Files) }

func (e *Ext) filterDefects(f scopeFilter, ds []Defect) []Defect {
	if f.all() {
		return ds
	}
	out := ds[:0:0]
	for _, d := range ds {
		if e.defectProject(d) == f.Project {
			out = append(out, d)
		}
	}
	return out
}

func (e *Ext) filterHits(f scopeFilter, hs []Hit) []Hit {
	if f.all() {
		return hs
	}
	out := hs[:0:0]
	for _, h := range hs {
		if e.defectProject(h.Defect) == f.Project {
			out = append(out, h)
		}
	}
	return out
}

func (e *Ext) filterRuns(f scopeFilter, rs []Run) []Run {
	if f.all() {
		return rs
	}
	out := rs[:0:0]
	for _, r := range rs {
		if e.projectOf(r.Project, r.Session, nil) == f.Project {
			out = append(out, r)
		}
	}
	return out
}
