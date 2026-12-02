package fonts

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/patyhank/cc-engine/internal/paths"
)

// FamilyCN is the family name of the optional CJK build, "Maple Mono NF CN".
// It is registered only when installed (InstalledCN). The WebViews do not
// serve it: they use the system CJK font, which is fine for prose and keeps
// the page weight down; only the native terminal switches to it.
const FamilyCN = "Maple Mono NF CN"

const (
	cnAsset  = "MapleMono-NF-CN-unhinted.zip"
	cnPrefix = "MapleMono-NF-CN-"
)

var cnStyles = []string{"Regular", "Bold", "Italic", "BoldItalic"}

// ReleaseURL is the GitHub API endpoint of the latest release. Tests point
// it at an httptest server.
var ReleaseURL = "https://api.github.com/repos/subframe7536/maple-font/releases/latest"

// HTTPClient is used for every request (no timeout: the zip is ~150 MB;
// callers cancel through the context).
var HTTPClient = http.DefaultClient

// DirCN is where the CN build lives: ~/.cce/fonts/maple-cn.
func DirCN() string { return filepath.Join(paths.Home(), "fonts", "maple-cn") }

func cnFile(style string) string { return cnPrefix + style + ".ttf" }

// InstalledCN reports whether all four CN faces are installed.
func InstalledCN() bool {
	for _, s := range cnStyles {
		if st, err := os.Stat(filepath.Join(DirCN(), cnFile(s))); err != nil || st.IsDir() {
			return false
		}
	}
	return true
}

var (
	cnMu         sync.Mutex
	cnRegistered bool
)

// RegisterCN registers the installed CN faces under FamilyCN. It is a no-op
// (nil) when they are not installed or were already registered.
func RegisterCN(register func(data []byte, family string) error) error {
	cnMu.Lock()
	defer cnMu.Unlock()
	if cnRegistered || !InstalledCN() {
		return nil
	}
	for _, s := range cnStyles {
		b, err := os.ReadFile(filepath.Join(DirCN(), cnFile(s)))
		if err == nil {
			err = register(b, FamilyCN)
		}
		if err != nil {
			return err
		}
	}
	cnRegistered = true
	return nil
}

// RemoveCN deletes the installed CN build. A font already registered in this
// process stays registered until restart, but TerminalFamilyList drops it.
func RemoveCN() error { return os.RemoveAll(DirCN()) }

// TerminalFamilyList is the terminal's family list: the CN build first when
// installed, then Maple Mono and the system's monospace font.
func TerminalFamilyList() string {
	if InstalledCN() {
		return FamilyCN + ", " + terminalBase
	}
	return terminalBase
}

type release struct {
	Assets []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		Size int64  `json:"size"`
	} `json:"assets"`
}

func get(ctx context.Context, url string, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "cc-engine")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return resp, nil
}

// DownloadCN downloads the CN build of the latest release, verifies its
// SHA-256 and installs the four faces plus LICENSE.txt into DirCN()
// atomically. The partial download is kept (next to DirCN) so a retry
// resumes; progress may be nil.
func DownloadCN(ctx context.Context, progress func(done, total int64)) error {
	resp, err := get(ctx, ReleaseURL, map[string]string{"Accept": "application/vnd.github+json"})
	if err != nil {
		return fmt.Errorf("release lookup: %w", err)
	}
	var rel release
	err = json.NewDecoder(resp.Body).Decode(&rel)
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("release lookup: %w", err)
	}
	var zipURL, sumURL string
	var size int64
	for _, a := range rel.Assets {
		switch a.Name {
		case cnAsset:
			zipURL, size = a.URL, a.Size
		case cnAsset + ".sha256":
			sumURL = a.URL
		}
	}
	if zipURL == "" || sumURL == "" {
		return errors.New("release has no " + cnAsset + " (or its .sha256)")
	}
	want, err := fetchSum(ctx, sumURL)
	if err != nil {
		return err
	}

	root := filepath.Dir(DirCN())
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	part := filepath.Join(root, "maple-cn.zip.part")
	if err := fetchResumable(ctx, zipURL, part, size, progress); err != nil {
		return err
	}
	got, err := fileSum(part)
	if err != nil {
		return err
	}
	if got != want {
		_ = os.Remove(part) // corrupt: do not resume from it
		return fmt.Errorf("checksum mismatch: got %s, want %s", got, want)
	}
	if err := install(part, root); err != nil {
		return err
	}
	_ = os.Remove(part)
	return nil
}

func fetchSum(ctx context.Context, url string) (string, error) {
	resp, err := get(ctx, url, nil)
	if err != nil {
		return "", fmt.Errorf("checksum: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(b))
	if len(f) == 0 || len(f[0]) != 64 {
		return "", errors.New("checksum: unexpected .sha256 content")
	}
	return strings.ToLower(f[0]), nil
}

func fileSum(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fetchResumable downloads url into part, continuing from its current size
// with a Range request when the server supports it.
func fetchResumable(ctx context.Context, url, part string, size int64, progress func(done, total int64)) error {
	var have int64
	if st, err := os.Stat(part); err == nil {
		have = st.Size()
	}
	hdr := map[string]string{}
	if have > 0 {
		if size > 0 && have == size {
			if progress != nil {
				progress(have, size)
			}
			return nil // already complete; checksum decides
		}
		hdr["Range"] = "bytes=" + strconv.FormatInt(have, 10) + "-"
	}
	resp, err := get(ctx, url, hdr)
	if err != nil {
		if have > 0 && strings.Contains(err.Error(), "416") {
			_ = os.Remove(part) // stale partial bigger than the file
			return fetchResumable(ctx, url, part, size, progress)
		}
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	flag := os.O_WRONLY | os.O_CREATE
	switch {
	case resp.StatusCode == http.StatusPartialContent && have > 0:
		flag |= os.O_APPEND
	default:
		have = 0 // server ignored Range: start over
		flag |= os.O_TRUNC
	}
	total := have + resp.ContentLength
	if resp.ContentLength < 0 {
		total = size
	}
	f, err := os.OpenFile(part, flag, 0o644)
	if err != nil {
		return err
	}
	done := have
	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return werr
			}
			done += int64(n)
			if progress != nil {
				progress(done, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return fmt.Errorf("download: %w", rerr) // partial kept for resume
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if total > 0 && done != total {
		return fmt.Errorf("download: got %d of %d bytes", done, total)
	}
	return nil
}

// install extracts the wanted entries of the zip into a temp dir under root
// and swaps it in for DirCN().
func install(zipPath, root string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		_ = os.Remove(zipPath)
		return fmt.Errorf("open zip: %w", err)
	}
	defer zr.Close()
	tmp, err := os.MkdirTemp(root, "maple-cn.tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	want := map[string]bool{"LICENSE.txt": false}
	for _, s := range cnStyles {
		want[cnFile(s)] = false
	}
	for _, e := range zr.File {
		name := filepath.Base(filepath.FromSlash(e.Name)) // never trust paths in the zip
		if _, ok := want[name]; !ok || e.FileInfo().IsDir() {
			continue
		}
		if err := extract(e, filepath.Join(tmp, name)); err != nil {
			return err
		}
		want[name] = true
	}
	for n, ok := range want {
		if !ok && n != "LICENSE.txt" {
			return errors.New("zip lacks " + n)
		}
	}
	dst := DirCN()
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func extract(e *zip.File, dst string) error {
	r, err := e.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
