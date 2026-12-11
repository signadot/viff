package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

// THE DIFF OF A PULL REQUEST is computed here, on the runner's own mirror, never in a task's
// checkout: the task can write its checkout's configuration, and git run there would run a
// `diff.external` or a textconv driver it names as the runner, which holds the forge's token. No
// sandbox reaches the mirrors, so their configuration is the runner's alone. git runs as tidy
// runs it (gitEnv: PATH alone, no global or system configuration), with `--no-textconv
// --no-ext-diff` besides, so a `.gitattributes` in the diffed tree that names a driver runs
// nothing; and with literal pathspecs, so a path is a file's name and nothing else. It is between
// two commit ids, never two refs: the commits the runner recorded it put at a checkout's
// `mirror/<base>` and `mirror/<head>` (Tree.Recorded). It reads no remote.

// DiffTimeout is how long one diff of a mirror may take. It holds the mirror's lock while it runs,
// since a collection (tidy) runs under that lock and may repack beneath a reader.
const DiffTimeout = 3 * time.Minute

// MirrorDiff is a window on the diff of two commits: Text is the bytes From to To of the diff,
// which is Size bytes in all. Missing is a commit of the two that the mirror does not hold (one a
// collection took after a force push), and then there is no diff.
type MirrorDiff struct {
	Text           string
	From, To, Size int
	Missing        string
}

// HasCommit is whether the mirror of remote holds the commit id.
func (m *Mirrors) HasCommit(ctx context.Context, remote, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, DiffTimeout)
	defer cancel()
	dir := m.Dir(remote)
	lock := m.lockFor(dir)
	lock.Lock()
	defer lock.Unlock()
	return hasCommit(ctx, dir, id)
}

// Diff is the diff of the mirror of remote from base to head, as `git diff base...head` gives it
// (from where head forked from base), of one path where path is not "", read from byte from: as
// much as fits room, where a byte costs 1 and a line's end perLine more (what the reader adds to
// each line). A window ends at the last line's end that fits, or at a character's edge where one
// line is longer than room, and starts at a character's edge at or before from. The whole diff is
// counted and only the window kept, so a large diff is never held whole.
func (m *Mirrors) Diff(ctx context.Context, remote, base, head, path string, from, room, perLine int) (MirrorDiff, error) {
	ctx, cancel := context.WithTimeout(ctx, DiffTimeout)
	defer cancel()
	dir := m.Dir(remote)
	lock := m.lockFor(dir)
	lock.Lock()
	defer lock.Unlock()
	for _, id := range []string{base, head} {
		has, err := hasCommit(ctx, dir, id)
		if err != nil {
			return MirrorDiff{}, err
		}
		if !has {
			return MirrorDiff{Missing: id}, nil
		}
	}
	args := []string{"-C", dir, "diff", "--no-textconv", "--no-ext-diff", "--no-color", base + "..." + head}
	if path != "" {
		args = append(args, "--", path)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(gitEnv(), "GIT_LITERAL_PATHSPECS=1")
	var stderr bytes.Buffer
	cmd.Stderr = &limited{&stderr, 4 << 10}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return MirrorDiff{}, err
	}
	if err := cmd.Start(); err != nil {
		return MirrorDiff{}, fmt.Errorf("git diff: %w", err)
	}
	w := &window{from: from, room: room, perLine: perLine, start: max(0, from-utf8.UTFMax+1)}
	_, copyErr := io.Copy(w, out)
	if err := cmd.Wait(); err != nil {
		return MirrorDiff{}, fmt.Errorf("git diff %s...%s: %w: %s", ShortSha(base), ShortSha(head), err, strings.TrimSpace(stderr.String()))
	}
	if copyErr != nil {
		return MirrorDiff{}, fmt.Errorf("git diff %s...%s: %w", ShortSha(base), ShortSha(head), copyErr)
	}
	return w.result(), nil
}

// hasCommit is whether the repository at dir holds commit id. An id that is not a full commit id
// is an error: what is diffed is a recorded commit, never a name.
func hasCommit(ctx context.Context, dir, id string) (bool, error) {
	if !IsCommitID(id) {
		return false, fmt.Errorf("%q is not a commit id", id)
	}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "cat-file", "-e", id+"^{commit}")
	cmd.Env = gitEnv()
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.As(err, &exit):
		// git says it has no such commit (or no such repository: a mirror not made has none).
		return false, nil
	}
	return false, err
}

// IsCommitID is whether id is a full commit id: 40 hex digits, in lower case as git writes them.
func IsCommitID(id string) bool {
	if len(id) != 40 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// window keeps the bytes of a stream a diff's window can hold, and counts them all.
type window struct {
	from, room, perLine int
	// start is where kept begins: a few bytes before from, so the window can start at the edge of
	// the character from is in.
	start int
	kept  []byte
	size  int
	full  bool
}

func (w *window) Write(p []byte) (int, error) {
	n := len(p)
	pos := w.size
	w.size += n
	if w.full || pos+n <= w.start {
		return n, nil
	}
	if pos < w.start {
		p = p[w.start-pos:]
	}
	// A window holds at most room bytes past where it starts, each costing 1 at least.
	limit := w.from - w.start + w.room + 1
	if need := limit - len(w.kept); len(p) > need {
		p, w.full = p[:need], true
	}
	w.kept = append(w.kept, p...)
	return n, nil
}

// result is the window: from from (at a character's edge), up to the last line's end that fits
// the room, or all of the rest where it fits, or a character's edge where a line does not.
func (w *window) result() MirrorDiff {
	d := MirrorDiff{From: w.from, To: w.from, Size: w.size}
	if w.from >= w.size {
		return d
	}
	off := w.from - w.start
	for off > 0 && !utf8.RuneStart(w.kept[off]) {
		off--
	}
	d.From = w.start + off
	b := w.kept[off:]
	cost, end, lastLine := 0, 0, -1
	for end < len(b) {
		c := 1
		if b[end] == '\n' {
			c += w.perLine
		}
		if cost+c > w.room {
			break
		}
		cost += c
		if b[end] == '\n' {
			lastLine = end
		}
		end++
	}
	cut := end
	switch {
	case d.From+end == w.size:
	case lastLine >= 0:
		cut = lastLine + 1
	default:
		for cut > 0 && !utf8.RuneStart(b[cut]) {
			cut--
		}
	}
	d.Text, d.To = string(b[:cut]), d.From+cut
	return d
}

// limited writes to w until n bytes are written, and drops the rest: what git says on stderr is
// for a message, and needs no more than its start.
type limited struct {
	w *bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if left := l.n - l.w.Len(); left > 0 {
		l.w.Write(p[:min(len(p), left)])
	}
	return len(p), nil
}
