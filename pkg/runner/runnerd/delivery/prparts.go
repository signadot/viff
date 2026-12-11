package delivery

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// THE PARTS OF A PULL REQUEST THAT CHANGE 2 BRINGS, each under the rule of read.go: `files`,
// `commits` and `checks` from GitHub's REST listings, `threads` from its GraphQL, and `diff`
// from the runner's mirror (prcheckout.go). Each pages by `after` and `before`, finding its
// place in the listing by place and never by comparing ids or assuming GitHub's order.

// filesPer is how many files a page of `/pulls/{n}/files` asks for: GitHub's most.
const filesPer = 100

// filesMost is the most files GitHub lists for a pull request; the diff holds every one.
const filesMost = 3000

// ghFile is a file a pull request changes, as GitHub lists it.
type ghFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
}

// fileItem is a changed file as a read's item: its status, its path (`old -> new` for a rename)
// and the lines it adds and removes. Its path is its id.
func fileItem(f ghFile) item {
	name := f.Filename
	if f.PreviousFilename != "" && f.PreviousFilename != f.Filename {
		name = f.PreviousFilename + " -> " + f.Filename
	}
	return item{id: f.Filename, head: fmt.Sprintf("%s %s +%d -%d", f.Status, name, f.Additions, f.Deletions)}
}

// filesPart is `part: files`: the files pull request p changes, a page at a time, from past
// a.after or just before a.before, under the checkout's notice and, for a task with a shell, the
// `git diff` that gives their diff. GitHub lists at most filesMost; the rest are counted, and
// part: diff, which holds every file, is named.
func filesPart(ctx context.Context, hc *http.Client, token, one string, p ghPR, title string, v checkoutView, c *prCheckout, a readArgs) (string, string, error) {
	head := title
	if v.notice != "" {
		head += "\n" + v.notice
	}
	if cmd := v.command(c, ""); cmd != "" {
		head += "\nto diff them in the checkout: " + cmd
	}
	files := part{noun: "file(s)", by: "file", name: "files"}
	l := newListing(ctx, hc, token, one+"/files", fileItem, a.hints, false)
	l.per = filesPer
	total, err := l.count()
	if err != nil {
		return "", "", fmt.Errorf("reading the files of pull request #%d: %w", p.Number, err)
	}
	files.total = total
	if p.ChangedFiles > total && total >= filesMost {
		files.end = fmt.Sprintf("; GitHub lists %d of the %d files changed, and %d more are not listed: part: diff holds every file", total, p.ChangedFiles, p.ChangedFiles-total)
	}
	room := a.budget - len(head) - 1
	if a.before != "" {
		out, found, err := readBack(l, files, a, room)
		switch {
		case err != nil:
			return "", "", fmt.Errorf("reading the files of pull request #%d: %w", p.Number, err)
		case !found:
			return "", fmt.Sprintf("no file %s among the files of pull request #%d; read them from the first with part: files", a.before, p.Number), nil
		}
		return head + "\n" + out, "", nil
	}
	items, upTo, found, _, _, err := l.past(a.after, enoughFor(a.budget, a.limit))
	switch {
	case err != nil:
		return "", "", fmt.Errorf("reading the files of pull request #%d: %w", p.Number, err)
	case !found:
		return "", fmt.Sprintf("no file %s among the files of pull request #%d; read them from the first with part: files", a.after, p.Number), nil
	}
	files.items, files.beyond = items, max(0, total-upTo-len(items))
	return head + "\n" + files.page(a.after, room, a.limit), "", nil
}

// changes is the overview's line of what pull request p changes, and the parts that read it.
func changes(p ghPR, v checkoutView) string {
	diff := "the diff: part: diff"
	if !v.diffable {
		diff = "the diff: none here"
	}
	return fmt.Sprintf("%d file(s) changed, +%d -%d: part: files; %s; %d commit(s): part: commits",
		p.ChangedFiles, p.Additions, p.Deletions, diff, p.Commits)
}

// checkoutLines is the overview's lines of the checkout: its notice, and for a task with a shell
// the `git diff` of the pull request.
func checkoutLines(v checkoutView, c *prCheckout) string {
	var b strings.Builder
	if v.notice != "" {
		b.WriteString("\n" + v.notice)
	}
	if cmd := v.command(c, ""); cmd != "" {
		b.WriteString("\nto diff it in the checkout: " + cmd)
	}
	return b.String()
}
