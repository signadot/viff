// Command gensystems writes docs/_data/systems.json from the embedded system
// documents in pkg/systems — the same documents viff serves at
// `mirror.systems.<name>`. It is the one source the docs tables and the viff.dev
// landing render the systems/verbs facts from, so none of them is hand-typed or
// can drift from what viff actually honours.
//
// Run it through the repo's generate idiom:
//
//	make generate        # rewrites docs/_data/systems.json
//	make check-generate  # fails in CI if the committed file is stale
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"go.viff.dev/viff/pkg/systems"
)

type outVerb struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type outAttr struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type outSystem struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Attributes  []outAttr `json:"attributes,omitempty"`
	Verbs       []outVerb `json:"verbs"`
}

type out struct {
	Note    string      `json:"_note"`
	Counts  map[string]int `json:"counts"`
	Systems []outSystem `json:"systems"`
}

// moduleRoot walks up from the working directory to the directory holding go.mod,
// so the tool writes to the same place whether run from the repo root (make) or
// from pkg/systems (go:generate).
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("gensystems: no go.mod found above %s", dir)
		}
		dir = parent
	}
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gensystems:", err)
		os.Exit(1)
	}
}

func run() error {
	docs := systems.All()
	sort.Slice(docs, func(i, j int) bool { return docs[i].Name < docs[j].Name })

	o := out{
		Note:    "Generated from pkg/systems/documents/*.tony by scripts/gensystems — do not edit. Run: make generate",
		Counts:  map[string]int{},
		Systems: make([]outSystem, 0, len(docs)),
	}
	verbCount := 0
	for _, d := range docs {
		s := outSystem{Name: d.Name, Description: d.Description}
		verbs := append([]systems.Verb(nil), d.Verbs...)
		sort.Slice(verbs, func(i, j int) bool { return verbs[i].Name < verbs[j].Name })
		for _, v := range verbs {
			s.Verbs = append(s.Verbs, outVerb{Name: v.Name, Description: v.Description})
			verbCount++
		}
		attrs := append([]systems.Attribute(nil), d.Attributes...)
		sort.Slice(attrs, func(i, j int) bool { return attrs[i].Name < attrs[j].Name })
		for _, a := range attrs {
			s.Attributes = append(s.Attributes, outAttr{Name: a.Name, Description: a.Description})
		}
		o.Systems = append(o.Systems, s)
	}
	o.Counts["systems"] = len(o.Systems)
	o.Counts["verbs"] = verbCount

	root, err := moduleRoot()
	if err != nil {
		return err
	}
	dst := filepath.Join(root, "docs", "_data", "systems.json")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		return err
	}
	fmt.Printf("gensystems: wrote %s (%d systems, %d verbs)\n", dst, o.Counts["systems"], o.Counts["verbs"])
	return nil
}
