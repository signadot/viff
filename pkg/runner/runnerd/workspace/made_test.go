package workspace

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"go.viff.dev/viff/pkg/runner"
)

// A COMMIT IS WHAT HASHES TO ITS ID. The checkout's object store is the task's to write, and
// go-git reads an object by its file's name. A person's commit whose object file is rewritten to
// carry the task's trailers still isn't the task's: Made reads no message the id doesn't cover.
func TestMadeBelievesNoObjectRewrittenUnderItsID(t *testing.T) {
	l := &runner.Launch{ID: "p1", Agent: &runner.Agent{Name: "codex"}, Provenance: runner.Provenance{Principal: "user:ana@example.com"}}
	origin := initRepo(t)
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	repos := []Repo{{Repo: runner.Repo{Repo: "acme/svc", From: "main"}, Remote: origin}}
	ws, err := m.Open(context.Background(), l.ID, repos, t.TempDir(), IdentityFor(l))
	if err != nil {
		t.Fatal(err)
	}
	tree := ws.Trees[0]
	h := plumbing.NewHash(tree.Head)
	if tree.Made(h, l) {
		t.Fatal("the seed commit, a person's, reads as the task's")
	}

	// The task's own commit is its own.
	if err := os.WriteFile(filepath.Join(tree.Dir, "work.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if made, err := tree.CommitWork(l, "did the work"); err != nil || !made {
		t.Fatalf("committing the task's work: made %v, %v", made, err)
	}
	if own := tipOf(t, tree); !tree.Made(own, l) {
		t.Error("the task's own commit doesn't read as its own")
	}

	// Rewrite the seed's object, as a task's shell can: the same commit, with a message that
	// ends in the task's trailers, stored loose under the seed's id.
	repo, err := git.PlainOpen(tree.Dir)
	if err != nil {
		t.Fatal(err)
	}
	o, err := repo.Storer.EncodedObject(plumbing.CommitObject, h)
	if err != nil {
		t.Fatal(err)
	}
	r, err := o.Reader()
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	forged := append(bytes.TrimRight(content, "\n"), []byte("\n\n"+strings.Join(RequiredTrailers(l), "\n")+"\n")...)
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	fmt.Fprintf(zw, "commit %d\x00", len(forged))
	zw.Write(forged)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(tree.Dir, ".git", "objects", tree.Head[:2], tree.Head[2:])
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	// Removed first, not written through: the file is a link to the mirror's.
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, z.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}

	// The premise: go-git reads the rewritten message under the seed's id.
	repo, err = git.PlainOpen(tree.Dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.CommitObject(h)
	if err != nil {
		t.Fatal(err)
	}
	if MissingTrailers(c.Message, l) != "" {
		t.Fatalf("the rewritten object isn't what go-git reads, so this test shows nothing: %q", c.Message)
	}
	if tree.Made(h, l) {
		t.Error("a commit whose object was rewritten to carry the task's trailers reads as the task's")
	}
}
