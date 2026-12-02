package fonts

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"context"
)

func fakeZip(t *testing.T, withAll bool) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(n, body string) {
		w, _ := zw.Create(n)
		w.Write([]byte(body))
	}
	add("junk/Other.ttf", "x")
	for i, s := range cnStyles {
		if !withAll && i == 3 {
			continue
		}
		add("TTF/"+cnFile(s), "font-"+s)
	}
	add("LICENSE.txt", "ofl")
	zw.Close()
	return buf.Bytes()
}

func serve(t *testing.T, data []byte, sum string, rangeOK bool, hits *int32) {
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/rel", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "cc-engine" {
			t.Errorf("user agent %q", r.Header.Get("User-Agent"))
		}
		json.NewEncoder(w).Encode(map[string]any{"assets": []map[string]any{
			{"name": cnAsset, "browser_download_url": srv.URL + "/zip", "size": len(data)},
			{"name": cnAsset + ".sha256", "browser_download_url": srv.URL + "/sum"},
		}})
	})
	mux.HandleFunc("/sum", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(sum + "  " + cnAsset + "\n")) })
	mux.HandleFunc("/zip", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		if rg := r.Header.Get("Range"); rg != "" && rangeOK {
			off, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-off))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[off:])
			return
		}
		w.Write(data)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	old := ReleaseURL
	ReleaseURL = srv.URL + "/rel"
	HTTPClient = srv.Client()
	t.Cleanup(func() { ReleaseURL = old })
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestDownloadCN(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	data := fakeZip(t, true)
	var hits int32
	serve(t, data, sum(data), true, &hits)
	if InstalledCN() || TerminalFamilyList() != terminalBase {
		t.Fatal("installed before download")
	}
	var last, total int64
	if err := DownloadCN(context.Background(), func(d, tt int64) { last, total = d, tt }); err != nil {
		t.Fatal(err)
	}
	if last != int64(len(data)) || total != last {
		t.Errorf("progress %d/%d", last, total)
	}
	if !InstalledCN() || !strings.HasPrefix(TerminalFamilyList(), FamilyCN+", ") {
		t.Fatal("not installed")
	}
	if _, err := os.Stat(filepath.Join(DirCN(), "Other.ttf")); err == nil {
		t.Error("extracted an unwanted file")
	}
	if b, _ := os.ReadFile(filepath.Join(DirCN(), "LICENSE.txt")); string(b) != "ofl" {
		t.Error("license missing")
	}
	n := 0
	cnRegistered = false
	if err := RegisterCN(func(b []byte, fam string) error {
		if fam != FamilyCN {
			t.Errorf("family %q", fam)
		}
		n++
		return nil
	}); err != nil || n != 4 {
		t.Fatalf("register err=%v n=%d", err, n)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(DirCN()), "maple-cn.zip.part")); err == nil {
		t.Error("part file left behind")
	}
	if err := RemoveCN(); err != nil || InstalledCN() {
		t.Fatal("remove failed")
	}
}

func TestDownloadCNResume(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	data := fakeZip(t, true)
	var hits int32
	serve(t, data, sum(data), true, &hits)
	root := filepath.Dir(DirCN())
	os.MkdirAll(root, 0o755)
	half := len(data) / 2
	os.WriteFile(filepath.Join(root, "maple-cn.zip.part"), data[:half], 0o644)
	var first int64 = -1
	if err := DownloadCN(context.Background(), func(d, _ int64) {
		if first < 0 {
			first = d
		}
	}); err != nil {
		t.Fatal(err)
	}
	if first <= int64(half) || !InstalledCN() {
		t.Errorf("did not resume: first progress %d, half %d", first, half)
	}
}

func TestDownloadCNBadChecksum(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	data := fakeZip(t, true)
	var hits int32
	serve(t, data, strings.Repeat("0", 64), true, &hits)
	err := DownloadCN(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if InstalledCN() {
		t.Error("installed despite bad checksum")
	}
	if _, e := os.Stat(filepath.Join(filepath.Dir(DirCN()), "maple-cn.zip.part")); e == nil {
		t.Error("corrupt part kept")
	}
}

func TestDownloadCNMissingFace(t *testing.T) {
	t.Setenv("CCE_HOME", t.TempDir())
	data := fakeZip(t, false)
	var hits int32
	serve(t, data, sum(data), false, &hits)
	if err := DownloadCN(context.Background(), nil); err == nil || InstalledCN() {
		t.Fatalf("err=%v installed=%v", err, InstalledCN())
	}
}

func TestDownloadCNLive(t *testing.T) {
	if os.Getenv("CCE_LIVE") != "1" {
		t.Skip("CCE_LIVE=1 downloads ~150 MB")
	}
	t.Setenv("CCE_HOME", t.TempDir())
	ReleaseURL = "https://api.github.com/repos/subframe7536/maple-font/releases/latest"
	HTTPClient = http.DefaultClient
	if err := DownloadCN(context.Background(), nil); err != nil || !InstalledCN() {
		t.Fatalf("err=%v", err)
	}
}
