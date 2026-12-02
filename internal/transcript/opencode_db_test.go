package transcript

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/patyhank/cc-engine/pkg/model"
)

func newOCDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(p)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(3000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		"CREATE TABLE session (id text PRIMARY KEY, directory text NOT NULL DEFAULT '', time_created integer NOT NULL DEFAULT 0)",
		"CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)",
		"CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)",
		"INSERT INTO session(id) VALUES ('ses_1')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return p, db
}

func ocMsg(t *testing.T, db *sql.DB, id, role string, ms int64) {
	t.Helper()
	_, err := db.Exec("INSERT INTO message VALUES (?, 'ses_1', ?, ?, ?)", id, ms, ms,
		fmt.Sprintf(`{"role":%q,"time":{"created":%d}}`, role, ms))
	if err != nil {
		t.Fatal(err)
	}
}

func ocPutPart(t *testing.T, db *sql.DB, id, msg string, created, updated int64, data string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO part VALUES (?, ?, 'ses_1', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET time_updated = excluded.time_updated, data = excluded.data`, id, msg, created, updated, data)
	if err != nil {
		t.Fatal(err)
	}
}

const editPart = `{"type":"tool","tool":"edit","callID":"c1","state":{"status":"%s","input":{"filePath":"/x/y/z.go","oldString":"a","newString":"a\nb"}}}`

func TestOpenCodeDBIncremental(t *testing.T) {
	p, db := newOCDB(t)
	ref := OpenCodeRef(p, "ses_1")
	ocMsg(t, db, "msg_1", "user", 1000)
	ocMsg(t, db, "msg_2", "assistant", 1001)
	ocPutPart(t, db, "prt_1", "msg_1", 1000, 1000, `{"type":"text","text":"你好"}`)
	ocPutPart(t, db, "prt_2", "msg_2", 1001, 1001, `{"type":"reasoning","text":"hidden"}`)
	ocPutPart(t, db, "prt_3", "msg_2", 1002, 1002, fmt.Sprintf(editPart, "running"))
	ocPutPart(t, db, "prt_4", "msg_2", 1003, 1003, `{"type":"tool","tool":"apply_patch","state":{"status":"completed","input":{"patchText":"x"},"metadata":{"files":[{"filePath":"a/b/c.go","additions":3,"deletions":1}]}}}`)

	s := New(nil)
	if err := s.Ingest("o", model.AgentOpenCode, ref); err != nil {
		t.Fatal(err)
	}
	got := s.List("o", 0)
	if len(got) != 3 || got[0].Kind != model.OutUser || got[1].Tool.Summary != "y/z.go · +2 −1" || got[1].Tool.Status != "running" ||
		got[2].Tool.Summary != "b/c.go · +3 −1" {
		t.Fatalf("first: %+v", got)
	}
	// unchanged -> nothing new; tool completes, text streams in place, new part appended
	_ = s.Ingest("o", model.AgentOpenCode, ref)
	ocPutPart(t, db, "prt_3", "msg_2", 1002, 1010, fmt.Sprintf(editPart, "completed"))
	ocPutPart(t, db, "prt_5", "msg_2", 1011, 1011, `{"type":"text","text":"do"}`)
	_ = s.Ingest("o", model.AgentOpenCode, ref)
	ocPutPart(t, db, "prt_5", "msg_2", 1011, 1012, `{"type":"text","text":"done"}`)
	_ = s.Ingest("o", model.AgentOpenCode, ref)
	got = s.List("o", 0)
	if len(got) != 4 || got[1].Tool.Status != "ok" || got[3].Text != "done" {
		t.Fatalf("update: %+v", got)
	}
	if err := s.Ingest("o2", model.AgentOpenCode, OpenCodeDBPrefix+filepath.ToSlash(p)); err == nil {
		t.Fatal("want error for ref without session id")
	}
	s.Forget("o")
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	dl := time.Now().Add(d)
	for time.Now().Before(dl) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestOpenCodeDBWatchLive(t *testing.T) {
	p, db := newOCDB(t)
	ref := OpenCodeRef(p, "ses_1")
	ocMsg(t, db, "msg_1", "assistant", 1000)
	s := New(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.Watch(ctx, "w", model.AgentOpenCode, ref); err != nil {
		t.Fatal(err)
	}
	// a second Watch is a no-op
	if err := s.Watch(ctx, "w", model.AgentOpenCode, ref); err != nil {
		t.Fatal(err)
	}
	ocPutPart(t, db, "prt_1", "msg_1", 1001, 1001, `{"type":"text","text":"a"}`)
	waitFor(t, 800*time.Millisecond, "first part", func() bool { return len(s.List("w", 0)) == 1 })
	// streaming: the same part grows; the item is replaced, never duplicated
	for i, txt := range []string{"ab", "abc", "abcd"} {
		ocPutPart(t, db, "prt_1", "msg_1", 1001, int64(1002+i), `{"type":"text","text":"`+txt+`"}`)
		want := txt
		waitFor(t, 800*time.Millisecond, "stream "+txt, func() bool {
			l := s.List("w", 0)
			return len(l) == 1 && l[0].Text == want
		})
	}
	ocPutPart(t, db, "prt_2", "msg_1", 1010, 1010, fmt.Sprintf(editPart, "running"))
	waitFor(t, 800*time.Millisecond, "tool", func() bool { return len(s.List("w", 0)) == 2 })
	s.Forget("w")
}

func TestWatchJSONLLive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	s := New(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := s.Watch(ctx, "j", model.AgentClaude, p); err != nil { // file does not exist yet
		t.Fatal(err)
	}
	writeFile(t, p, `{"type":"user","message":{"role":"user","content":"hi"}}`+"\n")
	waitFor(t, 800*time.Millisecond, "jsonl line", func() bool { return len(s.List("j", 0)) == 1 })
	appendFile(t, p, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"yo"}]}}`+"\n")
	waitFor(t, 800*time.Millisecond, "appended line", func() bool { return len(s.List("j", 0)) == 2 })
}

// TestOpenCodeDBLive reads the real opencode.db read-only and prints counts
// only (CCE_LIVE=1).
func TestOpenCodeDBLive(t *testing.T) {
	if os.Getenv("CCE_LIVE") != "1" {
		t.Skip("CCE_LIVE != 1")
	}
	p := DefaultOpenCodeDB()
	if _, err := os.Stat(p); err != nil {
		t.Skip("no opencode.db")
	}
	db, err := sql.Open("sqlite", openCodeDSN(p))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var sid string
	if err := db.QueryRow("SELECT id FROM session ORDER BY time_updated DESC LIMIT 1").Scan(&sid); err != nil {
		t.Fatal(err)
	}
	s := New(nil, WithCap(100000))
	if err := s.Ingest("live", model.AgentOpenCode, OpenCodeRef("", sid)); err != nil {
		t.Fatal(err)
	}
	t.Logf("latest session: %d items", len(s.List("live", 0)))
}
