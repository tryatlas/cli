package hosts

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A service host typed anywhere else would be reached with a self-hosted
// account too (ADR-0019).
func TestServiceHostsAreNamedHereOnly(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path == filepath.Join(root, "internal", "hosts") {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				code, _, _ := strings.Cut(line, "// ")
				if strings.Contains(code, "tryatlas.cc") {
					t.Errorf("%s:%d names a service host; take it from internal/hosts", path, i+1)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
