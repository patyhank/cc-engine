package rootcause

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/patyhank/cc-engine/pkg/extapi"
	"github.com/patyhank/cc-engine/pkg/model"
)

// Report is the input of rootcause_analyze / rootcause_record.
type Report struct {
	Symptom      string   `json:"symptom"`
	FixSummary   string   `json:"fix_summary"`
	Diff         string   `json:"diff,omitempty"`
	Files        []string `json:"files,omitempty"`
	Cause        string   `json:"cause,omitempty"`
	Mechanism    string   `json:"mechanism,omitempty"`
	WhyPossible  string   `json:"why_possible,omitempty"`
	WhyNotCaught string   `json:"why_not_caught,omitempty"`
	Siblings     []string `json:"siblings,omitempty"`
	Prevention   string   `json:"prevention,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	FixKind      string   `json:"fix_kind,omitempty"` // record only
	Skeptic      *bool    `json:"skeptic,omitempty"`  // analyze only; default from settings
}

// Depth is the root-cause ladder level, 0..4.
type Depth int

var depthNames = [...]string{"L0 症狀", "L1 直接原因", "L2 機制", "L3 成因", "L4 系統性預防"}

func (d Depth) String() string {
	if d >= 0 && int(d) < len(depthNames) {
		return depthNames[d]
	}
	return fmt.Sprintf("L%d", int(d))
}

var (
	kwCause     = regexp.MustCompile(`(?i)root cause|\bcause[sd]?\b|because|due to|根因|原因|由於|因為`)
	kwMechanism = regexp.MustCompile(`(?i)mechanism|race|leak|overflow|stale|deadlock|invariant|導致|機制|造成|競態|洩漏|狀態`)
	kwPossible  = regexp.MustCompile(`(?i)design|contract|allowed|possible|why it could|設計|契約|型別|才會|缺口|可能發生`)
	kwNotCaught = regexp.MustCompile(`(?i)not caught|missed|no test|lack of test|untested|lint|review|沒被|沒有測試|缺少測試|未覆蓋|沒擋`)
	kwSiblings  = regexp.MustCompile(`(?i)sibling|similar|other places|all other|同類|其他位置|其他地方|全部修`)
	kwPrevent   = regexp.MustCompile(`(?i)regression test|prevent|assert|guard rail|lint rule|回歸測試|防止|防護|斷言|規則`)
)

// AssessDepth estimates how far up the ladder a report got and returns the
// questions still unanswered up to want. Explicit fields count first; keywords
// in fix_summary are a fallback. It is a heuristic; the skeptic has the last word.
func AssessDepth(r Report, want Depth) (Depth, []string) {
	has := func(field string, kw *regexp.Regexp) bool {
		return strings.TrimSpace(field) != "" || kw.MatchString(r.FixSummary)
	}
	reached := Depth(-1)
	if strings.TrimSpace(r.Symptom) != "" {
		reached = 0
	}
	steps := []struct {
		ok bool
		q  string
	}{
		{has(r.Cause, kwCause), "L1：直接原因是什麼？指出程式碼位置與證據（log、重現步驟）。"},
		{has(r.Mechanism, kwMechanism), "L2：機制是什麼？為什麼會產生錯誤的狀態？推論請標 [HYPOTHESIS]。"},
		{(strings.TrimSpace(r.WhyPossible) != "" || kwPossible.MatchString(r.FixSummary)) &&
			(strings.TrimSpace(r.WhyNotCaught) != "" || kwNotCaught.MatchString(r.FixSummary)),
			"L3：為什麼這個問題有可能發生（設計/型別/契約缺口），以及為什麼沒被測試、型別、lint 或 review 擋下？"},
		{(len(r.Siblings) > 0 || kwSiblings.MatchString(r.FixSummary)) &&
			(strings.TrimSpace(r.Prevention) != "" || kwPrevent.MatchString(r.FixSummary)),
			"L4：同類問題在 codebase 其他位置有嗎？列出清單並全修，再加上回歸測試、斷言或 lint 規則。"},
	}
	var missing []string
	stop := false
	for i, st := range steps {
		lvl := Depth(i + 1)
		if reached < 0 {
			stop = true
		}
		if !stop && st.ok {
			reached = lvl
			continue
		}
		stop = true
		if lvl <= want {
			missing = append(missing, st.q)
		}
	}
	if reached < 0 {
		reached = 0
		missing = append([]string{"L0：請先描述症狀（觀察到什麼、在什麼條件下）。"}, missing...)
	}
	return reached, missing
}

// SimilarDefect is a knowledge-base hit shown with an analysis.
type SimilarDefect struct {
	ID      model.ID `json:"id"`
	Symptom string   `json:"symptom"`
	Cause   string   `json:"cause,omitempty"`
	FixKind string   `json:"fixKind"`
	Score   float64  `json:"score"`
}

// SkepticResult is the cross-model audit verdict.
type SkepticResult struct {
	Model      string   `json:"model"`
	Verdict    string   `json:"verdict"` // accept | reject | unavailable
	Objections []string `json:"objections,omitempty"`
	Missing    []string `json:"missing,omitempty"`
	Upstream   string   `json:"upstream,omitempty"`
	Note       string   `json:"note,omitempty"`
}

// Analysis is the output of rootcause_analyze.
type Analysis struct {
	Depth         string          `json:"depth"`
	DepthLevel    int             `json:"depthLevel"`
	RequiredDepth int             `json:"requiredDepth"`
	MeetsDepth    bool            `json:"meetsDepth"`
	Surface       Detection       `json:"surfacePatch"`
	Missing       []string        `json:"missing,omitempty"`
	Similar       []SimilarDefect `json:"similar,omitempty"`
	Recurrence    string          `json:"recurrence,omitempty"`
	Skeptic       *SkepticResult  `json:"skeptic,omitempty"`
	Next          string          `json:"next"`
}

func (e *Ext) tools() []extapi.MCPTool {
	return []extapi.MCPTool{
		{
			Name:        "analyze",
			Description: "對一次修復做根因分析：評估深度 (L0-L4)、偵測表面修補、比對缺陷知識庫，並可交給另一個模型質疑。在宣稱修好之前呼叫。",
			InputSchema: json.RawMessage(`{"type":"object","required":["symptom","fix_summary"],"properties":{
"symptom":{"type":"string"},"fix_summary":{"type":"string"},"diff":{"type":"string","description":"unified diff; defaults to this turn's edits"},
"files":{"type":"array","items":{"type":"string"}},
"cause":{"type":"string"},"mechanism":{"type":"string"},"why_possible":{"type":"string"},"why_not_caught":{"type":"string"},
"siblings":{"type":"array","items":{"type":"string"}},"prevention":{"type":"string"},"skeptic":{"type":"boolean"}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var r Report
				if err := json.Unmarshal(in, &r); err != nil {
					return nil, err
				}
				return e.Analyze(ctx, caller, r)
			},
		},
		{
			Name:        "progress",
			Description: "根因分析進度：每找到一層（L0-L4）就呼叫一次，讓使用者在面板上即時看到。最後仍要呼叫 rootcause_analyze 與 rootcause_record。",
			InputSchema: json.RawMessage(`{"type":"object","required":["layer","text"],"properties":{
"layer":{"type":"string","enum":["L0","L1","L2","L3","L4"]},"text":{"type":"string","description":"這一層的結論"},
"evidence":{"type":"array","items":{"type":"string"},"description":"證據：重現步驟、log、程式碼位置"},
"hypothesis":{"type":"boolean","description":"只是推論、尚無證據時為 true"}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var p Progress
				if err := json.Unmarshal(in, &p); err != nil {
					return nil, err
				}
				return e.Progress(caller, p)
			},
		},
		{
			Name:        "record",
			Description: "把根因報告存進缺陷知識庫（之後可用 rootcause_search 查詢，再發時會自動比對）。",
			InputSchema: json.RawMessage(`{"type":"object","required":["symptom"],"properties":{
"symptom":{"type":"string"},"fix_summary":{"type":"string"},"files":{"type":"array","items":{"type":"string"}},
"cause":{"type":"string"},"mechanism":{"type":"string"},"why_possible":{"type":"string"},"why_not_caught":{"type":"string"},
"siblings":{"type":"array","items":{"type":"string"}},"prevention":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}},
"fix_kind":{"type":"string","enum":["root_fix","symptom_patch"]},"diff":{"type":"string"}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var r Report
				if err := json.Unmarshal(in, &r); err != nil {
					return nil, err
				}
				return e.Record(caller, r)
			},
		},
		{
			Name:        "search",
			Description: "查詢缺陷知識庫（BM25，症狀/根因/標籤/檔案）。",
			InputSchema: json.RawMessage(`{"type":"object","required":["query"],"properties":{"query":{"type":"string"},"limit":{"type":"integer","default":5}}}`),
			Handle: func(ctx context.Context, h extapi.Host, caller model.ID, in json.RawMessage) (any, error) {
				var a struct {
					Query string `json:"query"`
					Limit int    `json:"limit"`
				}
				if err := json.Unmarshal(in, &a); err != nil {
					return nil, err
				}
				if a.Limit <= 0 {
					a.Limit = 5
				}
				hits := e.projectSearch(caller, a.Query, 50)
				if len(hits) > a.Limit {
					hits = hits[:a.Limit]
				}
				return hits, nil
			},
		},
	}
}

func (e *Ext) ensureKB() *KB {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.kb == nil && e.host != nil {
		e.kb = OpenKB(e.host.Storage())
	}
	return e.kb
}

// Search queries the knowledge base.
func (e *Ext) Search(query string, limit int) []Hit {
	kb := e.ensureKB()
	if kb == nil {
		return nil
	}
	return kb.Search(query, limit)
}

func reportText(r Report) string {
	return strings.Join([]string{r.Symptom, r.Cause, r.Mechanism, r.FixSummary, strings.Join(r.Tags, " "), strings.Join(r.Files, " ")}, " ")
}

// Analyze evaluates a report. caller is the session, used for the default diff
// and to pick a skeptic model different from the session's.
func (e *Ext) Analyze(ctx context.Context, caller model.ID, r Report) (*Analysis, error) {
	if strings.TrimSpace(r.Symptom) == "" && strings.TrimSpace(r.FixSummary) == "" {
		return nil, fmt.Errorf("symptom 與 fix_summary 至少要填一個")
	}
	set := e.settings()
	diff := r.Diff
	if diff == "" {
		e.mu.Lock()
		if s := e.sessions[caller]; s != nil {
			diff = joinChanges(s.changes)
			if diff == "" {
				diff = s.lastDiff
			}
		}
		e.mu.Unlock()
	}
	e.noteSubmitted(caller, r)
	want := Depth(set.MinDepth)
	got, missing := AssessDepth(r, want)
	a := &Analysis{
		Depth: got.String(), DepthLevel: int(got), RequiredDepth: set.MinDepth, MeetsDepth: got >= want,
		Surface: Detect(diff, set.SurfaceThreshold), Missing: missing,
	}
	if a.Surface.Surface {
		a.Missing = append(a.Missing, "表面修補偵測命中（"+a.Surface.Summary()+"）：請解釋為什麼這不是在掩蓋症狀。")
	}
	if e.ensureKB() != nil {
		hits := e.projectSearch(caller, reportText(r), 50)
		if len(hits) > 3 {
			hits = hits[:3]
		}
		prior := 0
		for _, h := range hits {
			if h.Matched < 2 {
				continue
			}
			a.Similar = append(a.Similar, SimilarDefect{ID: h.Defect.ID, Symptom: h.Defect.Symptom, Cause: h.Defect.Cause, FixKind: h.Defect.FixKind, Score: h.Score})
			if h.Defect.FixKind == "symptom_patch" {
				prior++
			}
		}
		if len(a.Similar) > 0 {
			a.Recurrence = "缺陷知識庫有相似的舊案例，上次只修了表面嗎？"
			if prior > 0 {
				a.Recurrence = "相似的舊案例當時只做了表面修補，這次是同一個根因再發的可能性很高。"
			}
		}
	}
	useSkeptic := set.Skeptic
	if r.Skeptic != nil {
		useSkeptic = *r.Skeptic
	}
	if useSkeptic && got >= 1 {
		a.Skeptic = e.skeptic(ctx, caller, r, set)
		if a.Skeptic.Verdict == "reject" {
			a.Missing = append(a.Missing, "質疑者不接受這個根因："+strings.Join(a.Skeptic.Objections, "；"))
		}
	}
	switch {
	case a.Skeptic != nil && a.Skeptic.Verdict == "reject":
		a.Next = "根因被質疑，請回應質疑並補上證據後重新呼叫 rootcause_analyze。"
	case !a.MeetsDepth || a.Surface.Surface:
		a.Next = "還沒達到要求的深度，請回答 missing 中的問題後再次分析。"
	default:
		a.Next = "深度足夠。請呼叫 rootcause_record 存進缺陷知識庫。"
	}
	e.noteAnalysis(caller, a)
	return a, nil
}

// Record stores a report in the knowledge base.
func (e *Ext) Record(caller model.ID, r Report) (map[string]any, error) {
	kb := e.ensureKB()
	if kb == nil {
		return nil, fmt.Errorf("extension not activated")
	}
	if strings.TrimSpace(r.Symptom) == "" {
		return nil, fmt.Errorf("symptom 為必填")
	}
	set := e.settings()
	got, _ := AssessDepth(r, Depth(set.MinDepth))
	det := Detect(r.Diff, set.SurfaceThreshold)
	kind := r.FixKind
	if kind == "" {
		kind = "root_fix"
		if det.Surface || got < 2 {
			kind = "symptom_patch"
		}
	}
	tags := append([]string(nil), r.Tags...)
	for _, f := range det.Findings {
		tags = appendUnique(tags, f.Rule)
	}
	d := Defect{
		ID: model.NewID("d"), Time: e.now(), Session: caller, Symptom: r.Symptom, FixSummary: r.FixSummary,
		Cause: r.Cause, Mechanism: r.Mechanism, WhyPossible: r.WhyPossible, WhyNotCaught: r.WhyNotCaught,
		Siblings: r.Siblings, Prevention: r.Prevention, Files: r.Files, Module: moduleOf(r.Files),
		Tags: tags, Depth: int(got), FixKind: kind,
	}
	d.Project = e.projectOf("", caller, r.Files)
	if err := kb.Add(d); err != nil {
		return nil, err
	}
	// Recurring root-cause tags are fuel for the skills engine.
	recur := 0
	for _, t := range r.Tags {
		if n := kb.CountTag(t); n > recur {
			recur = n
		}
	}
	e.noteRecorded(caller, r, d.ID)
	if e.host != nil {
		payload := "defect.recorded"
		if recur >= 3 {
			payload = "defect.recurring"
		}
		data, _ := json.Marshal(map[string]any{"type": payload, "id": d.ID, "tags": d.Tags, "module": d.Module, "symptom": d.Symptom, "cause": d.Cause, "count": recur})
		e.host.Events().Publish(model.Event{ID: model.NewID("e"), Kind: model.EvExtension, Time: e.now(), Session: caller, Source: ExtID, Data: data})
		_ = e.host.UI().Post(PanelID, map[string]any{"type": "defect", "defect": d})
	}
	return map[string]any{"id": d.ID, "depth": got.String(), "fixKind": kind, "recurrence": recur}, nil
}

func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

func moduleOf(files []string) string {
	if len(files) == 0 {
		return ""
	}
	f := strings.ReplaceAll(files[0], "\\", "/")
	if i := strings.LastIndex(f, "/"); i >= 0 {
		return f[:i]
	}
	return ""
}

// ---------------------------------------------------------------- skeptic

// pickSkepticModel chooses a model different from the session's.
func (e *Ext) pickSkepticModel(ctx context.Context, session model.ID, set Settings) (model.ModelRef, bool) {
	cur := ""
	curAgent := model.AgentID("")
	if s, ok := e.host.Sessions().Get(session); ok {
		cur = string(s.Agent) + ":" + s.Model
		curAgent = s.Agent
	}
	if set.SkepticModel != "" && set.SkepticModel != cur {
		return model.ModelRef(set.SkepticModel), true
	}
	infos, err := e.host.Agents().List(ctx)
	if err != nil {
		return "", false
	}
	var sameAgent model.ModelRef
	for _, a := range infos {
		if !a.Installed || a.LoggedIn == "no" {
			continue
		}
		models := a.Models
		if len(models) == 0 {
			models = []string{""}
		}
		for _, m := range models {
			ref := string(a.ID) + ":" + m
			if ref == cur {
				continue
			}
			if a.ID != curAgent {
				return model.ModelRef(ref), true
			}
			if sameAgent == "" {
				sameAgent = model.ModelRef(ref)
			}
		}
	}
	return sameAgent, sameAgent != ""
}

const skepticSystem = `You are a root-cause auditor with two seats.
Seat 1 (refuter): find observations or failure modes this root cause does NOT explain.
Seat 2 (systems view): decide whether the real cause is an upstream design/contract/process gap rather than the code that was patched.
Be concrete. Mark unsupported claims [UNVERIFIED]. Reply with JSON only:
{"verdict":"accept"|"reject","objections":[string],"missing_evidence":[string],"upstream_design_issue":string}`

func (e *Ext) skeptic(ctx context.Context, session model.ID, r Report, set Settings) *SkepticResult {
	ref, ok := e.pickSkepticModel(ctx, session, set)
	if !ok {
		return &SkepticResult{Verdict: "unavailable", Note: "沒有可用的其他模型"}
	}
	body, _ := json.MarshalIndent(map[string]any{
		"symptom": r.Symptom, "fix_summary": r.FixSummary, "cause": r.Cause, "mechanism": r.Mechanism,
		"why_possible": r.WhyPossible, "why_not_caught": r.WhyNotCaught, "siblings": r.Siblings,
		"prevention": r.Prevention, "files": r.Files, "diff": clip(r.Diff, 6000),
	}, "", "  ")
	resp, err := e.host.Agents().Complete(ctx, extapi.CompleteRequest{
		Model: ref, System: skepticSystem, Prompt: "Audit this root-cause report:\n" + string(body), ReadOnly: true, JSON: true,
	})
	res := &SkepticResult{Model: string(ref)}
	if err != nil {
		res.Verdict, res.Note = "unavailable", err.Error()
		return res
	}
	var out struct {
		Verdict    string   `json:"verdict"`
		Objections []string `json:"objections"`
		Missing    []string `json:"missing_evidence"`
		Upstream   string   `json:"upstream_design_issue"`
	}
	if err := json.Unmarshal([]byte(extractJSON(resp.Text)), &out); err != nil {
		res.Verdict, res.Note = "unavailable", "無法解析質疑者的回覆"
		return res
	}
	res.Verdict = strings.ToLower(out.Verdict)
	if res.Verdict != "accept" && res.Verdict != "reject" {
		res.Verdict = "reject"
	}
	res.Objections, res.Missing, res.Upstream = out.Objections, out.Missing, out.Upstream
	return res
}

// extractJSON returns the first top-level JSON object found in s (handles code fences).
func extractJSON(s string) string {
	i := strings.Index(s, "{")
	j := strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}

// ---------------------------------------------------------------- panel

// HandleView implements extapi.ViewHandler (cce.Call "ext.call" from the panel).
func (e *Ext) HandleView(ctx context.Context, _ extapi.Host, view, method string, args json.RawMessage) (any, error) {
	return e.HandlePanel(ctx, view, method, args)
}

// HandlePanel serves the panel page's requests.
func (e *Ext) HandlePanel(ctx context.Context, view, method string, args json.RawMessage) (any, error) {
	var sc scopeFilter
	_ = json.Unmarshal(args, &sc)
	switch method {
	case "state":
		kb := e.ensureKB()
		var ds []Defect
		if kb != nil {
			ds = kb.All()
		}
		return map[string]any{"defects": e.filterDefects(sc, ds), "reminders": e.filterReminders(sc, e.visibleReminders()),
			"runs": e.filterRuns(sc, e.Runs()), "settings": e.settings()}, nil
	case "search":
		var a struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(args, &a)
		return e.filterHits(sc, e.Search(a.Query, 50)), nil
	case "defect.archive", "defect.delete":
		var a struct {
			ID       model.ID `json:"id"`
			Archived bool     `json:"archived"`
		}
		_ = json.Unmarshal(args, &a)
		kb := e.ensureKB()
		if kb == nil || a.ID == "" {
			return nil, fmt.Errorf("找不到缺陷紀錄")
		}
		var ok bool
		var err error
		if method == "defect.delete" {
			ok, err = kb.Remove(a.ID)
		} else {
			_, ok, err = kb.Update(a.ID, func(d *Defect) { d.Archived = a.Archived })
		}
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("找不到缺陷紀錄 %s", a.ID)
		}
		return map[string]any{"ok": true}, nil
	case "remind.dismiss", "remind.task", "remind.send":
		var a struct {
			ID model.ID `json:"id"`
		}
		_ = json.Unmarshal(args, &a)
		return e.remindAction(ctx, method, a.ID)
	case "start":
		var a struct {
			Session model.ID `json:"session"`
		}
		_ = json.Unmarshal(args, &a)
		if err := e.cmdStart(ctx, e.host, extapi.CommandContext{Session: a.Session}); err != nil {
			return nil, err
		}
		return map[string]any{"runs": e.Runs()}, nil
	case "cancel", "remove":
		var a struct {
			ID model.ID `json:"id"`
		}
		_ = json.Unmarshal(args, &a)
		if method == "cancel" {
			e.CancelRun(a.ID, "使用者取消")
		} else {
			e.RemoveRun(a.ID)
		}
		return map[string]any{"runs": e.Runs()}, nil
	}
	return nil, fmt.Errorf("unknown method %q", method)
}
