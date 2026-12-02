package app

import (
	"context"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

// resumeFailWindow is how long after a resumed launch an early non-zero exit
// counts as "the agent could not resume" (unknown id, missing conversation).
const resumeFailWindow = 15 * time.Second

// EnablePersist starts keeping the tab list in path (sessions.json). Call it
// after the saved state was loaded and the tabs restored, so the restore does
// not overwrite what it is still reading.
func (m *Manager) EnablePersist(path string) {
	m.mu.Lock()
	m.store = &sessionStore{path: path}
	m.mu.Unlock()
	m.persist()
}

func (m *Manager) persist() {
	m.mu.Lock()
	if m.store == nil || m.frozen {
		m.mu.Unlock()
		return
	}
	list := make([]model.Session, 0, len(m.order))
	for _, id := range m.order {
		list = append(list, m.entries[id].sess)
	}
	st, active := m.store, m.active
	m.mu.Unlock()
	st.save(snapshotState(list, active))
}

// freeze writes the final state and stops further writes (app quit).
func (m *Manager) freeze() {
	m.persist()
	m.mu.Lock()
	m.frozen = true
	m.mu.Unlock()
}

// SetActive records the active tab for sessions.json.
func (m *Manager) SetActive(id model.ID) {
	m.mu.Lock()
	same := m.active == id
	m.active = id
	m.mu.Unlock()
	if !same {
		m.persist()
	}
}

// BusyCount is how many sessions are in the middle of a turn.
func (m *Manager) BusyCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.entries {
		if !e.dormant && e.sess.State == model.StateWorking {
			n++
		}
	}
	return n
}

// AddDormant registers a restored tab without starting its agent; Wake
// starts it (resuming the conversation).
func (m *Manager) AddDormant(it restoreItem) {
	t := it.Tab
	title := t.Title
	if title == "" {
		title = agentNames[t.Agent]
	}
	sess := model.Session{
		ID: t.ID, Title: title, Agent: t.Agent, Model: t.Model, Project: t.Project, Folder: t.Folder, Dir: it.Req.Dir,
		Worktree: it.Req.Worktree, Branch: it.Req.Branch, Task: t.Task, State: model.StateIdle,
		AgentRef: t.AgentRef, Transcript: t.Transcript, Created: t.Created,
	}
	if sess.Created.IsZero() {
		sess.Created = m.now()
	}
	m.install(t.ID, &entry{sess: sess, dormant: true, req: it.Req, notice: it.Notice, titlePri: titleExplicit})
	m.changed()
}

// IsDormant reports whether the tab is a restored one that has not started.
func (m *Manager) IsDormant(id model.ID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[id]
	return ok && e.dormant
}

// Wake starts the agent of a dormant tab, in place.
func (m *Manager) Wake(ctx context.Context, id model.ID) error {
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok || !e.dormant || e.waking {
		m.mu.Unlock()
		return nil
	}
	e.waking = true
	req, notice := e.req, e.notice
	m.mu.Unlock()
	if _, err := m.open(ctx, req, id); err != nil {
		m.mu.Lock()
		if e, ok := m.entries[id]; ok {
			e.waking = false
		}
		m.mu.Unlock()
		return err
	}
	if notice != "" {
		m.notify(id, notice)
	}
	return nil
}

// install registers the entry of a session, replacing the one already under
// that id (a woken dormant tab, a resume fallback) without moving the tab.
func (m *Manager) install(id model.ID, e *entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.entries[id]; ok {
		e.sess.Created = old.sess.Created
		if e.req.Resume != "" && e.sess.Transcript == "" {
			e.sess.Transcript = old.sess.Transcript
		}
		m.entries[id] = e
		return
	}
	m.entries[id] = e
	m.order = append(m.order, id)
}

// notify tells the user about something that happened to a session: a notice
// line in its output pane and a toast.
func (m *Manager) notify(id model.ID, text string) {
	if m.deps.Output != nil {
		m.deps.Output.Append(model.OutputItem{
			ID: model.NewID("o"), Session: id, Kind: model.OutNotice, Source: "cc-engine", Time: m.now(), Text: text,
		})
	}
	if m.onNotice != nil {
		m.onNotice(text)
	}
}

// resumeFailed handles a resumed launch that died right away: the agent could
// not continue the conversation, so the tab is reopened fresh (same id and
// place) with a notice. It reports whether it took over the exit.
func (m *Manager) resumeFailed(id model.ID, code int) bool {
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok || !e.resumed || code == 0 || m.now().Sub(e.started) > resumeFailWindow {
		m.mu.Unlock()
		return false
	}
	req, term, cleanup := e.req, e.term, e.cleanup
	e.resumed = false
	m.mu.Unlock()
	req.Resume = ""
	go func() {
		if term != nil {
			_ = term.Close()
		}
		if cleanup != nil {
			cleanup()
		}
		if _, err := m.open(context.Background(), req, id); err != nil {
			m.SetState(id, model.StateError)
			m.notify(id, "無法接回上次的對話,重新開啟也失敗: "+err.Error())
			return
		}
		m.notify(id, "無法接回上次的對話,已開新對話")
	}()
	return true
}
