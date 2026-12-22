package httpapi

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// importsOfNonTestFiles returns import paths of every non-test Go source file
// under dir, keyed by filename.
func importsOfNonTestFiles(t *testing.T, dir string) map[string][]string {
	t.Helper()
	result := make(map[string][]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") ||
			strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		imports := make([]string, 0, len(file.Imports))
		for _, imp := range file.Imports {
			value, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			imports = append(imports, value)
		}
		result[path] = imports
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	if len(result) == 0 {
		t.Fatalf("no non-test Go files found in %s", dir)
	}
	return result
}

func assertNoImports(t *testing.T, dir string, forbidden func(string) bool) {
	t.Helper()
	for file, imports := range importsOfNonTestFiles(t, dir) {
		for _, path := range imports {
			if forbidden(path) {
				t.Errorf("%s imports forbidden package %q", file, path)
			}
		}
	}
}

// TestDependencyBoundary guards the layering agreed in
// docs/engineering/inference-refactor.md:
//   - httpapi does not import modules/inference;
//   - modules/inference does not import httpapi/observability/store/net/http;
//   - contracts does not import modules.
func TestDependencyBoundary(t *testing.T) {
	const prefix = "token-exchange/gateway/internal/"

	t.Run("httpapi does not import modules/inference", func(t *testing.T) {
		assertNoImports(t, ".", func(path string) bool {
			return path == prefix+"modules/inference"
		})
	})

	t.Run("modules/inference stays infrastructure-free", func(t *testing.T) {
		assertNoImports(t, "../modules/inference", func(path string) bool {
			return path == "net/http" || strings.HasPrefix(path, "net/http/") ||
				strings.Contains(path, "prometheus") ||
				strings.HasPrefix(path, prefix+"httpapi") ||
				strings.HasPrefix(path, prefix+"observability") ||
				strings.HasPrefix(path, prefix+"store") ||
				strings.HasPrefix(path, prefix+"modules/")
		})
	})

	t.Run("contracts do not import modules", func(t *testing.T) {
		assertNoImports(t, "../contracts", func(path string) bool {
			return strings.HasPrefix(path, prefix+"modules/") ||
				path == "net/http" || strings.HasPrefix(path, "net/http/") ||
				strings.Contains(path, "prometheus") ||
				strings.HasPrefix(path, prefix+"store") ||
				strings.HasPrefix(path, prefix+"httpapi") ||
				strings.HasPrefix(path, prefix+"observability")
		})
	})
}
