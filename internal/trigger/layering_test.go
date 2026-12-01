package trigger

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// THE PACKAGES KEEP THEIR SHAPE. Three things are held: nothing below this package imports it;
// the charter as data imports nothing that runs; and flow, which tracks tasks, imports nothing
// that knows a rule.
func TestThePackagesKeepTheirShape(t *testing.T) {
	const root = "go.viff.dev/viff/internal/trigger"
	imports := map[string]map[string]bool{}
	dirs, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(d.Name(), "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			if imports[d.Name()] == nil {
				imports[d.Name()] = map[string]bool{}
			}
			for _, im := range parsed.Imports {
				p := strings.Trim(im.Path.Value, `"`)
				if p == root {
					t.Errorf("%s imports the engine package", f)
				}
				if rest, ok := strings.CutPrefix(p, root+"/"); ok {
					imports[d.Name()][rest] = true
				}
			}
		}
	}
	data := []string{"charter", "match", "ids", "refs", "action", "gate", "condition", "strata", "rules"}
	isData := map[string]bool{}
	for _, p := range data {
		isData[p] = true
		if imports[p] == nil {
			t.Errorf("package %s is not there to be checked", p)
		}
	}
	for _, p := range data {
		for dep := range imports[p] {
			if !isData[dep] {
				t.Errorf("%s is the charter as data, and imports %s, which runs", p, dep)
			}
		}
	}
	if imports["flow"] == nil {
		t.Fatal("package flow is not there to be checked")
	}
	for dep := range imports["flow"] {
		if dep != "match" {
			t.Errorf("flow tracks tasks and knows no rule, and imports %s", dep)
		}
	}
}
