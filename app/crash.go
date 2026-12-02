package app

import (
	"fmt"
	"log"
	"os/exec"
	"runtime"
	"strings"

	"github.com/patyhank/cc-engine/internal/crashlog"
	"github.com/patyhank/cc-engine/pkg/model"
)

// crashInfo describes an agent process that exited with a non-zero code. The
// tab shows it as an inline notice until it is restarted or dismissed.
type crashInfo struct {
	Code int
	Log  string // path of the crash log ("" when it could not be written)
}

// screenText is implemented by the real terminal (*terminal.Terminal.Text).
type screenText interface{ Text() string }

// Crash returns the crash notice of a session, if its agent died.
func (m *Manager) Crash(id model.ID) (crashInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[id]; ok && e.crash != nil {
		return *e.crash, true
	}
	return crashInfo{}, false
}

// DismissCrash hides the crash notice of a session.
func (m *Manager) DismissCrash(id model.ID) {
	m.mu.Lock()
	if e, ok := m.entries[id]; ok {
		e.crash = nil
	}
	m.mu.Unlock()
	m.changed()
}

// recordCrash writes the crash log of a session whose agent exited with a
// non-zero code and arms the tab notice. Sessions already closed are skipped.
func (m *Manager) recordCrash(id model.ID, code int) {
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	sess, term, argv, started := e.sess, e.term, e.argv, e.started
	m.mu.Unlock()

	rep := crashlog.SessionReport{
		Agent: string(sess.Agent), Session: string(id), Task: string(sess.Task), Argv: argv,
		Dir: sess.Dir, Code: code, Started: started, Ended: m.now(),
	}
	if st, ok := term.(screenText); ok {
		rep.Screen = st.Text()
	}
	rep.Detail = m.acpDetail(id)
	path, err := crashlog.WriteSession(rep)
	if err != nil {
		log.Printf("cc-engine: crash log for %s: %v", id, err)
	} else {
		log.Printf("cc-engine: %s %s exited with code %d, log %s", sess.Agent, id, code, path)
	}
	m.mu.Lock()
	if e, ok := m.entries[id]; ok {
		e.crash = &crashInfo{Code: code, Log: path}
	}
	m.mu.Unlock()
}

// acpDetail renders the agent's stderr tail and the last output items of an
// ACP session ("" for native sessions).
func (m *Manager) acpDetail(id model.ID) string {
	h := m.ACPSession(id)
	if h == nil {
		return ""
	}
	var b strings.Builder
	if t := h.Stderr(200); t != "" {
		b.WriteString("[agent stderr, last 200 lines]\n" + t + "\n")
	}
	if m.deps.Output != nil {
		b.WriteString("\n[last ACP messages]\n")
		for _, it := range m.deps.Output.List(id, 40) {
			text := it.Text
			if it.Tool != nil {
				text = strings.TrimSpace(it.Tool.Name + " " + text)
			}
			fmt.Fprintf(&b, "%s %-10s %s\n", it.Time.Format("15:04:05"), it.Kind, text)
		}
	}
	return b.String()
}

// crashNotice is the text of the inline notice of a crashed tab.
func crashNotice(agent model.AgentID, code int) string {
	name := agentNames[agent]
	if name == "" {
		name = string(agent)
	}
	return fmt.Sprintf("%s 已結束（代碼 %d）", name, code)
}

// openPath opens a file with the system's default application.
func openPath(p string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", p).Start()
	case "darwin":
		return exec.Command("open", p).Start()
	}
	return exec.Command("xdg-open", p).Start()
}
