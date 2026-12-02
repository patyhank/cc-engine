package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/patyhank/cc-engine/internal/core"
	"github.com/patyhank/cc-engine/internal/fsshare"
	"github.com/patyhank/cc-engine/pkg/model"
)

// ocPart is one opencode message part (storage/part/<msg>/*.json or an entry
// of an "opencode export" document).
type ocPart struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Text   string `json:"text"`
	Tool   string `json:"tool"`
	CallID string `json:"callID"`
	State  struct {
		Status string          `json:"status"`
		Input  json.RawMessage `json:"input"`
		Title  string          `json:"title"`
		Meta   struct {
			Files []struct {
				FilePath  string `json:"filePath"`
				Additions int    `json:"additions"`
				Deletions int    `json:"deletions"`
			} `json:"files"`
		} `json:"metadata"`
	} `json:"state"`
}

type ocInfo struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Time struct {
		Created int64 `json:"created"`
	} `json:"time"`
}

// ocPatchSummary summarizes opencode's apply_patch: the finished call's
// metadata lists per-file additions/deletions; before that the patch text does.
func ocPatchSummary(p ocPart, in map[string]any) string {
	if fs := p.State.Meta.Files; len(fs) > 0 {
		add, del := 0, 0
		for _, f := range fs {
			add += f.Additions
			del += f.Deletions
		}
		if len(fs) == 1 {
			return join(shortPath(fs[0].FilePath), plusMinus(add, del))
		}
		return join(fmt.Sprintf("%d 個檔案", len(fs)), plusMinus(add, del))
	}
	return summarizePatch(str(in, "patchText", "patch"))
}

func ocTime(ms int64, fallback time.Time) time.Time {
	if ms > 0 {
		return time.UnixMilli(ms)
	}
	return fallback
}

func ocItems(info ocInfo, parts []ocPart, now core.Clock) []keyed {
	ts := ocTime(info.Time.Created, now())
	var out []keyed
	for i, p := range parts {
		pid := p.ID
		if pid == "" {
			pid = fmt.Sprint(i)
		}
		key := info.ID + "/" + pid
		switch p.Type {
		case "text":
			if strings.TrimSpace(p.Text) == "" {
				continue
			}
			k := model.OutAssistant
			if info.Role == "user" {
				k = model.OutUser
			}
			out = append(out, keyed{key, model.OutputItem{Kind: k, Time: ts, Text: p.Text}})
		case "tool":
			st := map[string]string{"completed": "ok", "error": "error", "running": "running", "pending": "running"}[p.State.Status]
			in := decodeMap(p.State.Input)
			sum := summarizeTool(p.Tool, in)
			if p.Tool == "apply_patch" {
				sum = ocPatchSummary(p, in)
			}
			if sum == "" {
				sum = p.State.Title
			}
			out = append(out, keyed{key, model.OutputItem{Kind: model.OutTool, Time: ts,
				Tool: &model.ToolCall{Name: p.Tool, Summary: sum, Status: st}}})
		}
	}
	return out
}

// readOpenCode reads either an export JSON file or a storage message
// directory (<root>/message/<session>, with parts in <root>/part/<message>).
func readOpenCode(path string, now core.Clock) ([]keyed, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		b, err := fsshare.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var doc struct {
			Messages []struct {
				Info  ocInfo   `json:"info"`
				Parts []ocPart `json:"parts"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, fmt.Errorf("%w: not an opencode export: %v", ErrUnsupported, err)
		}
		var out []keyed
		for _, m := range doc.Messages {
			out = append(out, ocItems(m.Info, m.Parts, now)...)
		}
		return out, nil
	}
	root := filepath.Dir(filepath.Dir(path)) // <root>/message/<session> -> <root>
	ents, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // opencode ids sort by creation time
	var out []keyed
	for _, n := range names {
		var info ocInfo
		b, err := fsshare.ReadFile(filepath.Join(path, n))
		if err != nil || json.Unmarshal(b, &info) != nil {
			continue
		}
		if info.ID == "" {
			info.ID = strings.TrimSuffix(n, ".json")
		}
		pdir := filepath.Join(root, "part", info.ID)
		pents, _ := os.ReadDir(pdir)
		var pnames []string
		for _, e := range pents {
			if strings.HasSuffix(e.Name(), ".json") {
				pnames = append(pnames, e.Name())
			}
		}
		sort.Strings(pnames)
		var parts []ocPart
		for _, pn := range pnames {
			var p ocPart
			if pb, err := fsshare.ReadFile(filepath.Join(pdir, pn)); err == nil && json.Unmarshal(pb, &p) == nil {
				if p.ID == "" {
					p.ID = strings.TrimSuffix(pn, ".json")
				}
				parts = append(parts, p)
			}
		}
		out = append(out, ocItems(info, parts, now)...)
	}
	return out, nil
}
