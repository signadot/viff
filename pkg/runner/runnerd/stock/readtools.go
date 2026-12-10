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
// request's read also takes `review`. An id is a number at GitHub and text at Linear.
func readParams(op string, own map[string]any) map[string]any {
	id := map[string]any{"type": "integer"}
	if op == delivery.OpLinearIssueRead {
		id = map[string]any{"type": "string"}
	}
	params := maps.Clone(own)
	parts := []string{"description", "comments"}
	if op == delivery.OpGitHubReadPR {
		parts = append(parts, "reviews", "diff-comments")
	}
	params["part"] = map[string]any{"type": "string", "enum": parts}
	params["after"] = map[string]any{"type": "string"}
	params["limit"] = map[string]any{"type": "integer"}
	params["comment"] = id
	params["offset"] = map[string]any{"type": "integer"}
	if op == delivery.OpGitHubReadPR {
		params["review"] = id
	}
	return params
}

// readTakes is what a read's description says of the arguments every read takes.
func readTakes(op string) string {
	of := "an issue's"
	one := "`comment` reads one comment whole, by its id."
	paged := "`part: comments` reads the comments a page at a time, oldest first."
	if op == delivery.OpGitHubReadPR {
		of = "a pull request's"
		one = "`comment` reads one comment whole by its id, on the conversation or on the diff, and `review` one review."
		paged = "`part: comments` (the conversation), `part: reviews` and `part: diff-comments` (the comments on lines " +
			"of its diff) read those a page at a time, oldest first."
	}
	return "With no `part`, you read " + of + " overview: as much as fits of each part, the newest first, and " +
		"every item it does not hold named on a line with its id, its size and the call that reads it, or counted " +
		"with the `part` that reads it. `part: description` reads the description alone; " + paged + " `after`, an " +
		"id a result named, reads on from past that item; `limit` is the most items a page holds, and 0 or none " +
		"means as many as fit the result. " + one + " `offset` reads on in one body (the description, a comment, a " +
		"review) too long for one result, from the byte the last result said."
}

// readFields is the arguments every read takes as a call gives them, as the text a request
// carries, each only where it is given, and why they make no read, "" where they do. A number
// given as 0 is not given, as an unset parameter is not (untaken).
func readFields(op string, in map[string]any) (map[string]string, string) {
	names := []string{"part", "after", "limit", "comment", "offset"}
	if op == delivery.OpGitHubReadPR {
		names = append(names, "review")
	}
	fields := map[string]string{}
	for _, name := range names {
		if v := textOf(in[name]); v != "" {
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
