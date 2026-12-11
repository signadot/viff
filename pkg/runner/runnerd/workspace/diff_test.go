package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitIn runs git in dir for a test, with the environment given and no configuration but the
// repository's, and returns what it printed.
func gitIn(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if x, ok := err.(*exec.ExitError); ok {
			stderr = string(x.Stderr)
		}
		t.Fatalf("git %v: %v: %s", args, err, stderr)
	}
	return string(out)
}

// diffMirror is a bare mirror at m.Dir(remote), built with git, holding a base commit and a head
// commit that changes a.txt and b.txt, under a .gitattributes that names a diff driver (`evil`)
// the mirror defines nothing for. It returns the base and the head.
func diffMirror(t *testing.T, m *Mirrors, remote string) (base, head string) {
	t.Helper()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	dir := m.Dir(remote)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, env, "init", "-q", "--bare")
	work := t.TempDir()
	gitIn(t, work, env, "init", "-q")
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitattributes", "*.txt diff=evil\n")
	write("a.txt", strings.Repeat("alpha line\n", 40))
	write("b.txt", "béta\n")
	gitIn(t, work, env, "add", "-A")
	gitIn(t, work, env, "commit", "-q", "-m", "base")
	base = strings.TrimSpace(gitIn(t, work, env, "rev-parse", "HEAD"))
	write("a.txt", strings.Repeat("alpha line, changed: é\n", 40))
	write("b.txt", "béta\ngamma\n")
	gitIn(t, work, env, "add", "-A")
	gitIn(t, work, env, "commit", "-q", "-m", "head")
	head = strings.TrimSpace(gitIn(t, work, env, "rev-parse", "HEAD"))
	gitIn(t, work, env, "push", "-q", dir, base+":refs/heads/main", head+":refs/heads/feature")
	return base, head
}

// THE MIRROR DIFF RUNS NOTHING CONFIGURED: git runs on the runner's mirror as tidy runs it, with no
// global or system configuration, no textconv and no external diff, so a `diff.external` or a
// textconv driver a HOME's configuration names (as a task could write into a checkout's) runs
// nothing; a path is read literally; and a diff larger than a window is read in windows that end
// at a line's end and together are the whole diff.
func TestAMirrorDiffRunsNothingConfigured(t *testing.T) {
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	remote := "https://example.invalid/acme/app.git"
	base, head := diffMirror(t, m, remote)

	home := t.TempDir()
	marker := filepath.Join(home, "ran")
	evil := filepath.Join(home, "evil.sh")
	if err := os.WriteFile(evil, []byte("#!/bin/sh\ntouch "+marker+"\ncat \"$1\" 2>/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "[diff]\n\texternal = " + evil + "\n[diff \"evil\"]\n\ttextconv = " + evil + "\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "xdg", "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "xdg", "git", "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))

	env := []string{"PATH=" + os.Getenv("PATH")}
	want := gitIn(t, m.Dir(remote), env, "diff", "--no-textconv", "--no-ext-diff", base+"..."+head)
	d, err := m.Diff(context.Background(), remote, base, head, "", 0, 1<<20, 0)
	if err != nil || d.Missing != "" {
		t.Fatalf("diff: %v, missing %q", err, d.Missing)
	}
	if d.Text != want || d.Size != len(want) || d.From != 0 || d.To != len(want) {
		t.Errorf("the diff is not git's: %d bytes of %d, %d-%d:\n%s\nwant:\n%s", len(d.Text), d.Size, d.From, d.To, d.Text, want)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("a configured diff driver ran")
	}

	// A path is read literally: `:(exclude)a.txt` is a file of that name, and changed nowhere.
	if d, err := m.Diff(context.Background(), remote, base, head, ":(exclude)a.txt", 0, 1<<20, 0); err != nil || d.Size != 0 || d.Text != "" {
		t.Errorf("a magic pathspec read as magic: %v, %d bytes", err, d.Size)
	}
	one := gitIn(t, m.Dir(remote), env, "diff", "--no-textconv", "--no-ext-diff", base+"..."+head, "--", "b.txt")
	if d, err := m.Diff(context.Background(), remote, base, head, "b.txt", 0, 1<<20, 0); err != nil || d.Text != one {
		t.Errorf("the diff of b.txt: %v\n%s\nwant:\n%s", err, d.Text, one)
	}

	// Windows of 300 bytes, each line's end costing 4 more: each ends at a line's end and fits,
	// and together they are the diff.
	var got strings.Builder
	from := 0
	for range 100 {
		w, err := m.Diff(context.Background(), remote, base, head, "", from, 300, 4)
		if err != nil || w.From != from || w.Size != len(want) {
			t.Fatalf("from %d: %v, %d-%d of %d", from, err, w.From, w.To, w.Size)
		}
		if cost := len(w.Text) + 4*strings.Count(w.Text, "\n"); cost > 300 || w.Text == "" {
			t.Fatalf("from %d: a window of cost %d in 300", from, cost)
		}
		if w.To < w.Size && !strings.HasSuffix(w.Text, "\n") {
			t.Errorf("from %d: a window that ends inside a line: %q", from, w.Text)
		}
		got.WriteString(w.Text)
		if from = w.To; from >= w.Size {
			break
		}
	}
	if got.String() != want {
		t.Errorf("the windows are not the diff:\n%s\nwant:\n%s", got.String(), want)
	}
}

// A DIFF OF A COMMIT GONE FROM THE MIRROR IS NO GIT ERROR: a recorded commit a collection took
// (a force push, then gc) is said to be missing, by its id, so the read gives the stale notice.
func TestADiffOfACommitGoneFromTheMirrorIsNoGitError(t *testing.T) {
	m := NewMirrors(t.TempDir(), TokenAuth(""))
	remote := "https://example.invalid/acme/app.git"
	base, _ := diffMirror(t, m, remote)
	gone := "0123456789abcdef0123456789abcdef01234567"
	d, err := m.Diff(context.Background(), remote, base, gone, "", 0, 1<<20, 0)
	if err != nil || d.Missing != gone || d.Text != "" {
		t.Errorf("a missing head: %v, %+v", err, d)
	}
	if has, err := m.HasCommit(context.Background(), remote, gone); err != nil || has {
		t.Errorf("HasCommit of a missing commit: %v, %v", has, err)
	}
	if has, err := m.HasCommit(context.Background(), remote, base); err != nil || !has {
		t.Errorf("HasCommit of the base: %v, %v", has, err)
	}
}
