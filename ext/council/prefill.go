package council

import (
	"context"
	"strings"
	"sync"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Prefill is a council request assembled from a conversation; the 議會 panel
// shows it in the new-council form so the user can edit before 開議會.
type Prefill struct {
	Problem string   `json:"problem"`
	Context string   `json:"context"`
	Files   []string `json:"files"`
	Session model.ID `json:"session,omitempty"`
	Project model.ID `json:"project,omitempty"`
}

const (
	prefillMsgs     = 8    // recent user/assistant messages in the summary
	prefillMsgRunes = 700  // per message
	prefillCtxRunes = 4500 // whole summary
	prefillFiles    = 12
	prefillArts     = 5
	prefillScan     = 300 // output items inspected
)

var prefillFileTools = map[string]bool{"read": true, "view": true, "edit": true, "write": true, "multiedit": true, "apply_patch": true, "notebookedit": true}

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "…"
}

// looksLikePath accepts a tool summary's first segment as a file path.
func looksLikePath(p string) bool {
	if p == "" || len(p) > 260 || strings.ContainsAny(p, "\n\r*?|<>\"") {
		return false
	}
	return strings.ContainsAny(p, "/\\") || strings.Contains(p, ".")
}

// buildPrefill is pure: items are the session's output (oldest first),
// folders the project folders, artTitle resolves an artifact ref.
func buildPrefill(items []model.OutputItem, selection string, folders []string, artTitle func(model.ID) string) Prefill {
	var pf Prefill
	var msgs []string
	var lastUser string
	var files, arts []string
	seen := map[string]bool{}
	if len(items) > prefillScan {
		items = items[len(items)-prefillScan:]
	}
	for _, it := range items {
		switch it.Kind {
		case model.OutUser:
			if strings.TrimSpace(it.Text) != "" {
				lastUser = it.Text
				msgs = append(msgs, "【使用者】"+clipRunes(it.Text, prefillMsgRunes))
			}
		case model.OutAssistant:
			if strings.TrimSpace(it.Text) != "" {
				msgs = append(msgs, "【Agent】"+clipRunes(it.Text, prefillMsgRunes))
			}
		case model.OutTool:
			if it.Tool == nil || !prefillFileTools[strings.ToLower(it.Tool.Name)] {
				continue
			}
			p := strings.TrimSpace(strings.SplitN(it.Tool.Summary, " · ", 2)[0])
			if looksLikePath(p) && !seen[p] {
				seen[p] = true
				files = append(files, p)
			} else if seen[p] {
				// bump to most recent
				for i, f := range files {
					if f == p {
						files = append(append(files[:i:i], files[i+1:]...), p)
						break
					}
				}
			}
		case model.OutArtifact:
			if artTitle != nil && it.Ref != "" {
				if t := artTitle(it.Ref); t != "" {
					arts = append(arts, t)
				}
			}
		}
	}
	if len(msgs) > prefillMsgs {
		msgs = msgs[len(msgs)-prefillMsgs:]
	}
	if len(files) > prefillFiles {
		files = files[len(files)-prefillFiles:]
	}
	if len(arts) > prefillArts {
		arts = arts[len(arts)-prefillArts:]
	}
	pf.Problem = strings.TrimSpace(selection)
	if pf.Problem == "" {
		pf.Problem = clipRunes(lastUser, 2000)
	}
	var b strings.Builder
	if len(msgs) > 0 {
		b.WriteString("最近的對話：\n" + strings.Join(msgs, "\n\n"))
	}
	if len(arts) > 0 {
		b.WriteString("\n\n本對話最近的成品：" + strings.Join(arts, "、"))
	}
	pf.Context = clipRunes(b.String(), prefillCtxRunes)
	pf.Files = append(pf.Files, files...)
	for _, f := range folders {
		if f != "" && !seen[f] {
			seen[f] = true
			pf.Files = append(pf.Files, f)
		}
	}
	return pf
}

var prefillMu sync.Mutex
var prefillPending *Prefill

// cmdFromSession gathers the active tab's conversation and shows it pre-filled
// in the 議會 panel.
func (x *Ext) cmdFromSession(ctx context.Context, h extapi.Host, c extapi.CommandContext) error {
	return x.fromSession(h, c.Session, c.Project, c.Selection)
}

func (x *Ext) fromSession(h extapi.Host, session, project model.ID, selection string) error {
	var items []model.OutputItem
	var folders []string
	addFolder := func(f string) {
		if f != "" {
			folders = append(folders, f)
		}
	}
	if session != "" {
		items = h.Sessions().Output(session, prefillScan)
		if s, ok := h.Sessions().Get(session); ok {
			addFolder(s.Folder)
			if project == "" {
				project = s.Project
			}
		}
	}
	if project != "" {
		if p, ok := h.Projects().Get(project); ok {
			for _, f := range p.Folders {
				addFolder(f.Path)
			}
		}
	}
	pf := buildPrefill(items, selection, folders, func(id model.ID) string {
		if a, ok := h.Artifacts().Get(id); ok {
			return a.Title
		}
		return ""
	})
	pf.Session, pf.Project = session, project
	if pf.Problem == "" && pf.Context == "" {
		h.UI().Notify(model.Notification{Level: "warn", Text: "這個對話還沒有內容可以交給議會。"})
	}
	prefillMu.Lock()
	prefillPending = &pf
	prefillMu.Unlock()
	return h.UI().Post(ViewBoard, map[string]any{"type": "prefill", "prefill": pf, "open": true})
}

// takePrefill returns (and clears) a prefill the panel has not shown yet.
func takePrefill() *Prefill {
	prefillMu.Lock()
	defer prefillMu.Unlock()
	p := prefillPending
	prefillPending = nil
	return p
}
