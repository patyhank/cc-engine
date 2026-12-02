package transcript

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/patyhank/cc-engine/pkg/model"
)

const (
	watchDebounce = 100 * time.Millisecond
	watchPoll     = 250 * time.Millisecond // fallback when fsnotify is unavailable
	watchSafety   = 2 * time.Second        // stat check on top of fsnotify (missed events)
)

// watchedFiles lists the files whose change means new transcript content.
func watchedFiles(agent model.AgentID, path string) []string {
	if agent == model.AgentOpenCode && isOpenCodeDBRef(path) {
		db, _, err := parseOpenCodeRef(path)
		if err != nil {
			return nil
		}
		return []string{db, db + "-wal"}
	}
	return []string{path}
}

type fileSig struct {
	size int64
	mod  time.Time
}

func sigOf(files []string) []fileSig {
	out := make([]fileSig, len(files))
	for i, f := range files {
		if st, err := os.Stat(f); err == nil {
			out[i] = fileSig{st.Size(), st.ModTime()}
		}
	}
	return out
}

func sameSig(a, b []fileSig) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Watch tails a session's transcript live: it ingests once now and again
// ~100 ms after every change of the transcript file (for opencode: the db and
// its -wal) until ctx ends or Forget(session). fsnotify watches the parent
// directory (the file may not exist yet); without it, 250 ms stat polling is
// used. A second Watch for the same (session, agent, path) is a no-op. Items
// are published on the bus as soon as Ingest stores them; an item re-emitted
// with the same ID (a streaming part) replaces the earlier one.
func (s *Store) Watch(ctx context.Context, session model.ID, agent model.AgentID, path string) error {
	files := watchedFiles(agent, path)
	if len(files) == 0 {
		return ErrUnsupported
	}
	key := tailKey{session, path, agent}
	s.mu.Lock()
	if _, ok := s.watches[key]; ok {
		s.mu.Unlock()
		return nil
	}
	wctx, cancel := context.WithCancel(ctx)
	s.watches[key] = cancel
	s.mu.Unlock()

	// register fsnotify before the first ingest so no write falls in between
	events, closeW := watchDirs(files)
	_ = s.Ingest(session, agent, path)
	go func() {
		defer cancel()
		defer closeW()
		s.watchLoop(wctx, key, files, events)
		s.mu.Lock()
		if t := s.tails[key]; t != nil {
			t.closeDB()
		}
		if _, ok := s.watches[key]; ok {
			delete(s.watches, key)
		}
		s.mu.Unlock()
	}()
	return nil
}

// dbChanged reports whether another connection committed to the opencode db
// since the last probe. Windows delays file size/mtime notifications while the
// writer holds the WAL open, so file events alone are not reliable there;
// PRAGMA data_version on the long-lived read handle is.
func (s *Store) dbChanged(key tailKey, last *int64) bool {
	s.mu.Lock()
	t := s.tails[key]
	var db *sql.DB
	if t != nil {
		db = t.db
	}
	s.mu.Unlock()
	if db == nil {
		return false
	}
	var v int64
	if db.QueryRow("PRAGMA data_version").Scan(&v) != nil || v == *last {
		return false
	}
	*last = v
	return true
}

// watchDirs starts an fsnotify watcher on the files' parent directories. A
// nil channel means fsnotify is unavailable (callers poll instead).
func watchDirs(files []string) (<-chan fsnotify.Event, func()) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, func() {}
	}
	dirs := map[string]bool{}
	for _, f := range files {
		d := filepath.Dir(f)
		if !dirs[d] {
			dirs[d] = true
			if w.Add(d) != nil {
				_ = w.Close()
				return nil, func() {}
			}
		}
	}
	return w.Events, func() { _ = w.Close() }
}

func (s *Store) watchLoop(ctx context.Context, key tailKey, files []string, events <-chan fsnotify.Event) {
	session, agent, path := key.session, key.agent, key.path
	isDB := agent == model.AgentOpenCode && isOpenCodeDBRef(path)
	var dbVer int64 = -1
	ingest := func() { _ = s.Ingest(session, agent, path) }
	fallback := events == nil
	interval := watchSafety
	if fallback || isDB {
		interval = watchPoll
	}
	base := make([]string, len(files))
	for i, f := range files {
		base[i] = strings.ToLower(filepath.Clean(f))
	}
	match := func(name string) bool {
		n := strings.ToLower(filepath.Clean(name))
		for _, b := range base {
			if n == b {
				return true
			}
		}
		return false
	}
	last := sigOf(files)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	var debounce <-chan time.Time
	var timer *time.Timer
	arm := func() {
		if timer == nil {
			timer = time.NewTimer(watchDebounce)
			debounce = timer.C
		}
	}
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case ev, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if match(ev.Name) {
				arm()
			}
		case <-tick.C:
			if cur := sigOf(files); !sameSig(cur, last) {
				last = cur
				arm()
			} else if isDB && s.dbChanged(key, &dbVer) {
				arm()
			}
		case <-debounce:
			timer, debounce = nil, nil
			last = sigOf(files)
			ingest()
		}
	}
}
