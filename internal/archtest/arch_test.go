// Package archtest enforces the core/extension boundary: packages under ext/
// may import only pkg/... from this module.
package archtest

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mod = "github.com/patyhank/cc-engine/"

func TestExtensionsUseOnlyPublicAPI(t *testing.T) {
	root := filepath.Join("..", "..", "ext")
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			return nil
		}
		for _, im := range f.Imports {
			path := strings.Trim(im.Path.Value, "\"")
			if strings.HasPrefix(path, mod) && !strings.HasPrefix(path, mod+"pkg/") && !strings.HasPrefix(path, mod+"ext/") {
				t.Errorf("%s imports %s: extensions may only import %spkg/...", p, path, mod)
			}
		}
		return nil
	})
}
