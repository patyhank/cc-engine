package usage

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, registered as "sqlite"
)

// DefaultOpenCodeDB mirrors where opencode keeps its database
// ($XDG_DATA_HOME/opencode/opencode.db, else ~/.local/share/opencode/opencode.db).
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

func readOnlyDSN(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p}
	return u.String() + "?mode=ro&_pragma=busy_timeout(2000)"
}

// ReadOpenCode sums the token usage of assistant messages created since the
// start of today (message.data JSON: tokens{input,output,reasoning,cache{read,write}},
// cost). The database is opened read-only. opencode has no quota info, so only
// totals come back.
func ReadOpenCode(dbPath string, now time.Time) (Totals, error) {
	var tot Totals
	if _, err := os.Stat(dbPath); err != nil {
		return tot, err
	}
	db, err := sql.Open("sqlite", readOnlyDSN(dbPath))
	if err != nil {
		return tot, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	y, mo, d := now.Date()
	dayStart := time.Date(y, mo, d, 0, 0, 0, 0, now.Location())
	rows, err := db.Query(`SELECT time_created, data FROM message WHERE time_created >= ?`, dayStart.UnixMilli())
	if err != nil {
		return tot, err
	}
	defer rows.Close()
	for rows.Next() {
		var ms int64
		var data string
		if rows.Scan(&ms, &data) != nil {
			continue
		}
		in, out, cache, cost, ok := parseOpenCodeMessage(data)
		if !ok {
			continue
		}
		tot.TokensToday += in + out + cache
		tot.TokensTodayIO += in + out
		tot.CostToday += cost
		if now.Sub(time.UnixMilli(ms)) <= time.Hour {
			tot.TokensLastHour += in + out
		}
	}
	return tot, rows.Err()
}

// parseOpenCodeMessage extracts tokens from one message.data blob.
func parseOpenCodeMessage(data string) (in, out, cache int64, cost float64, ok bool) {
	var m struct {
		Role   string  `json:"role"`
		Cost   float64 `json:"cost"`
		Tokens *struct {
			Input     int64 `json:"input"`
			Output    int64 `json:"output"`
			Reasoning int64 `json:"reasoning"`
			Cache     struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	}
	if json.Unmarshal([]byte(data), &m) != nil || m.Tokens == nil {
		return 0, 0, 0, 0, false
	}
	t := m.Tokens
	return t.Input, t.Output + t.Reasoning, t.Cache.Read + t.Cache.Write, m.Cost, true
}
