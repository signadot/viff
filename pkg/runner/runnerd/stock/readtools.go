package stock

import (
	"maps"
	"strconv"
	"strings"

	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
)

// The arguments every tracker read takes beside its step's: what part of the thing to read, and
// how much of it (delivery's read.go says what each does). None of them is a field of the read's
// step: who may read a pull request or an issue may read every part of it, so the step a row and
// a ceiling decide is the same with or without them.

// readParams is a read's own parameters with the arguments every read takes beside them; a pull
// request's read also takes `review` and `commit`. An id is a number at GitHub for a
// comment or a review, and text elsewhere: `after` and `before` are text, since a part's ids are
// of its own kind (a thread's, a file's path, a commit's, a check's).
func readParams(op string, own map[string]any) map[string]any {
	id := map[string]any{"type": "integer"}
	if op == delivery.OpLinearIssueRead {
		id = map[string]any{"type": "string"}
	}
	params := maps.Clone(own)
	parts := []string{"description", "comments"}
	if op == delivery.OpGitHubReadPR {
		parts = append(parts, "reviews", "diff-comments", "threads", "files", "commits", "checks")
	}
	params["part"] = map[string]any{"type": "string", "enum": parts}
	params["after"] = map[string]any{"type": "string"}
	params["before"] = map[string]any{"type": "string"}
	params["limit"] = map[string]any{"type": "integer"}
	params["comment"] = id
	params["offset"] = map[string]any{"type": "integer"}
	if op == delivery.OpGitHubReadPR {
		params["review"] = id
		params["commit"] = map[string]any{"type": "string"}
	}
	return params
}

// readTakes is what a read's description says of the arguments every read takes.
func readTakes(op string) string {
	of := "an issue's"
	one := "`comment` reads one comment whole, by its id."
	paged := "`part: comments` reads the comments a page at a time, oldest first."
	bodies := "(the description, a comment)"
	if op == delivery.OpGitHubReadPR {
		of = "a pull request's"
		one = "`comment` reads one comment whole by its id, on the conversation or on the diff, `review` one review, " +
			"and `commit` one commit's whole message, by 7 to 40 digits of its id."
		paged = "`part: comments` (the conversation), `part: reviews`, `part: diff-comments` (the comments on lines " +
			"of its diff), `part: threads` (the same comments grouped by review thread, each with whether it is " +
			"resolved, outdated, and its file and line), `part: files` (each file changed, in the order GitHub lists them, with its status and " +
			"lines added and removed), `part: commits` (each with its whole message) and `part: checks` (every " +
			"check run and commit status on its head, by name, with its state and link) read those a page at a " +
			"time, oldest first where no other order is said. The overview and `part: files` say whether your " +
			"checkout has the pull request's commits, which side is behind and what brings it where it is not " +
			"(git-fetch), and give the two commits to diff it by in your checkout; with a shell, also the " +
			"`git diff` of them by their ids. A pull request whose head is in another repository (a fork) has " +
			"none. This read gives no diff itself. The overview names the issues a merge would close."
		bodies = "(the description, a comment, a review, a commit's message)"
	}
	return "With no `part`, you read " + of + " overview: as much as fits of each part, the newest first, and " +
		"every item it does not hold named on a line with its id, its size and the call that reads it, or counted " +
		"with the `part` that reads it. `part: description` reads the description alone; " + paged + " `after`, an " +
		"id a result named, reads on from past that item; `before`, an id a result named, reads the items just " +
		"before it, in the part's order, and is not given with `after`; `limit` is the most items a page holds, and 0 or " +
		"none means as many as fit the result. " + one + " `offset` reads on in one body " + bodies + " too long " +
		"for one result, from the byte the last result said."
}

// readFields is the arguments every read takes as a call gives them, as the text a request
// carries, each only where it is given, and why they make no read, "" where they do. A number
// given as 0 is not given, as an unset parameter is not (untaken). `after` and `before` given as
// text are carried as given, never trimmed: a file's path is its id, and one may begin or end
// with a space.
func readFields(op string, in map[string]any) (map[string]string, string) {
	names := []string{"part", "after", "before", "limit", "comment", "offset"}
	if op == delivery.OpGitHubReadPR {
		names = append(names, "review", "commit")
	}
	fields := map[string]string{}
	for _, name := range names {
		v := textOf(in[name])
		if raw, ok := in[name].(string); ok && (name == "after" || name == "before") {
			v = raw
		}
		if v != "" {
			fields[name] = v
		}
	}
	return fields, delivery.ReadRefusal(op, fields)
}

// textOf is a value a call gives as the text a request carries it as: a number as its digits,
// one that is no whole number as written (which no number reads as), 0 and nothing as "".
func textOf(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case int:
		if v != 0 {
			return strconv.Itoa(v)
		}
	case int64:
		if v != 0 {
			return strconv.FormatInt(v, 10)
		}
	case float64:
		switch {
		case v == 0:
		case v == float64(int64(v)):
			return strconv.FormatInt(int64(v), 10)
		default:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}
