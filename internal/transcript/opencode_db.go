package transcript

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // pure-Go driver, registered as "sqlite"

	"github.com/patyhank/cc-engine/internal/core"
)

// OpenCodeDBPrefix starts a transcript reference that points at opencode's
// sqlite store: "opencode-db://<path to opencode.db>#<session id>". An empty
// path means the default location.
const OpenCodeDBPrefix = "opencode-db://"

// OpenCodeRef builds the transcript reference for an opencode session id
// (dbPath "" = default store).
func OpenCodeRef(dbPath, sessionID string) string {
	if dbPath != "" {
		dbPath = filepath.ToSlash(dbPath)
	}
	return OpenCodeDBPrefix + dbPath + "#" + sessionID
}

// DefaultOpenCodeDB returns where opencode keeps its database
// ($XDG_DATA_HOME/opencode/opencode.db, else ~/.local/share/opencode/opencode.db,
// also on Windows). The file may not exist.
func DefaultOpenCodeDB() string {
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "opencode", "opencode.db")
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(h, ".local", "share", "opencode", "opencode.db")
}

func isOpenCodeDBRef(path string) bool { return strings.HasPrefix(path, OpenCodeDBPrefix) }

func parseOpenCodeRef(ref string) (dbPath, sessionID string, err error) {
	rest := strings.TrimPrefix(ref, OpenCodeDBPrefix)
	i := strings.LastIndex(rest, "#")
	if i < 0 || i == len(rest)-1 {
		return "", "", fmt.Errorf("transcript: opencode ref %q lacks a session id", ref)
	}
	dbPath, sessionID = rest[:i], rest[i+1:]
	if dbPath == "" {
		dbPath = DefaultOpenCodeDB()
	}
	return dbPath, sessionID, nil
}

// openCodeDSN opens the database read-only (never immutable, so WAL content
// written by a running opencode stays visible) with a busy timeout.
func openCodeDSN(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/x -> /C:/x
	}
	u := url.URL{Scheme: "file", Path: p}
	return u.String() + "?mode=ro&_pragma=busy_timeout(3000)"
}

// openOpenCodeDB opens the long-lived read-only handle for a ref. One
// connection only: queries are short, so opencode's writer is never blocked.
func openOpenCodeDB(ref string) (*sql.DB, string, error) {
	dbPath, sid, err := parseOpenCodeRef(ref)
	if err != nil {
		return nil, "", err
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, "", err
	}
	db, err := sql.Open("sqlite", openCodeDSN(dbPath))
	if err != nil {
		return nil, "", err
	}
	db.SetMaxOpenConns(1)
	return db, sid, nil
}

// readOpenCodeDB returns the parts of one session changed at or after since
// (a part's time_updated, ms) and the new cursor. Tool parts are rewritten in
// place by opencode as they progress, hence time_updated and not time_created.
func readOpenCodeDB(db *sql.DB, sid string, since int64, now core.Clock) ([]keyed, int64, error) {
	rows, err := db.Query(`SELECT p.id, p.message_id, p.time_created, p.time_updated, p.data,
		COALESCE(json_extract(m.data,'$.role'),''), COALESCE(json_extract(m.data,'$.time.created'),0)
		FROM part p JOIN message m ON m.id = p.message_id
		WHERE p.session_id = ? AND p.time_updated >= ?
		ORDER BY p.time_created, p.id`, sid, since)
	if err != nil {
		return nil, since, err
	}
	defer rows.Close()
	var out []keyed
	cursor := since
	for rows.Next() {
		var pid, mid, data, role string
		var created, updated, mcreated int64
		if err := rows.Scan(&pid, &mid, &created, &updated, &data, &role, &mcreated); err != nil {
			return out, cursor, err
		}
		if updated > cursor {
			cursor = updated
		}
		var p ocPart
		if json.Unmarshal([]byte(data), &p) != nil {
			continue
		}
		p.ID = pid
		info := ocInfo{ID: mid, Role: role}
		info.Time.Created = created
		if mcreated > 0 {
			info.Time.Created = mcreated
		}
		out = append(out, ocItems(info, []ocPart{p}, now)...)
	}
	return out, cursor, rows.Err()
}
