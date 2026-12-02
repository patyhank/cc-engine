package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/patyhank/cc-engine/pkg/model"
)

// clipboard is the part of transfer.Data the paste hook needs.
type clipboard interface {
	Formats() []transfer.Format
	Read(transfer.Format) ([]byte, error)
}

type pasteTarget interface{ Paste(text string) }

func hasFormat(fs []transfer.Format, want transfer.Format) bool {
	for _, f := range fs {
		if f == want {
			return true
		}
	}
	return false
}

// handleImagePaste implements the terminal OnPaste hook. When the clipboard
// holds an image and no text, the PNG is saved under dir; then
// (dir is resolved lazily, only when an image is pasted):
// the file path is pasted as text and true is returned. Claude Code turns a
// pasted image path into an [Image #n] attachment; a bare Ctrl+V never
// reaches its TUI because the terminal handles the paste itself.
//
// Any other clipboard (text, files) is left to the terminal (false).
func handleImagePaste(d clipboard, agent model.AgentID, dir func() string, target pasteTarget, now func() time.Time) bool {
	fs := d.Formats()
	if !hasFormat(fs, transfer.PNG) || hasFormat(fs, transfer.Text) {
		return false
	}
	data, err := d.Read(transfer.PNG)
	if err != nil || len(data) == 0 {
		return false
	}
	path, err := saveAttachment(dir(), "paste", ".png", data, now)
	if err != nil {
		return false
	}
	_ = agent
	target.Paste(path)
	return true
}

var attachSeq uint32

func saveAttachment(dir, prefix, ext string, data []byte, now func() time.Time) (string, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	seq := atomic.AddUint32(&attachSeq, 1)
	name := fmt.Sprintf("%s-%s-%d%s", prefix, now().Format("20060102-150405"), seq, ext)
	p := filepath.Join(dir, name)
	return p, os.WriteFile(p, data, 0o644)
}

// saveDataURL decodes a data: URL (base64) into a file under dir.
func saveDataURL(dir, dataURL string) (string, error) {
	rest, ok := strings.CutPrefix(dataURL, "data:")
	if !ok {
		return "", errors.New("not a data URL")
	}
	meta, payload, ok := strings.Cut(rest, ",")
	if !ok {
		return "", errors.New("malformed data URL")
	}
	mt, _, _ := strings.Cut(meta, ";")
	if mt == "" {
		mt = "image/png"
	}
	var data []byte
	var err error
	if strings.Contains(meta, ";base64") {
		data, err = base64.StdEncoding.DecodeString(payload)
	} else {
		data = []byte(payload)
	}
	if err != nil {
		return "", err
	}
	ext := ".bin"
	if exts, _ := mime.ExtensionsByType(mt); len(exts) > 0 {
		ext = exts[0]
	}
	if mt == "image/png" {
		ext = ".png"
	}
	return saveAttachment(dir, "upload", ext, data, nil)
}
