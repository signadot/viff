package stock

import (
	"reflect"
	"testing"

	"go.viff.dev/viff/pkg/codec"
	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
)

// A REVIEW'S COMMENTS ON LINES come as documents, the agent's own or viff-call-tool's parse of
// each `-comments`, and reach the runner as the review the channel carries. A comment with no
// line, or one that is no document, is said why.
func TestAReviewsCommentsReachTheRunner(t *testing.T) {
	in := map[string]any{"body": "two things", "comments": []any{
		map[string]any{"path": "main.go", "line": float64(12), "body": "here"},
		map[string]any{"path": "main.go", "line": int64(20), "start_line": int64(18), "side": "LEFT", "body": "and here"},
	}}
	a, why := reviewIn(in)
	if why != "" {
		t.Fatal(why)
	}
	if len(a.Comments) != 2 || a.Comments[0].Line != 12 || a.Comments[1].StartLine != 18 || a.Comments[1].Side != "LEFT" || a.Body != "two things" {
		t.Errorf("the review: %+v", a)
	}
	for _, c := range []struct {
		in   any
		want string
	}{
		{map[string]any{"path": "main.go", "body": "x"}, "comment 1 names no line"},
		{`{"path": "main.go", "line": 1, "body": "x"}`, "comment 1 is not one: a path, a line and a body"},
	} {
		if _, why := reviewIn(map[string]any{"comments": []any{c.in}}); why != c.want {
			t.Errorf("%v: %q, want %q", c.in, why, c.want)
		}
	}
	// What the tool sends is what the runner reads: the review, as the channel carries it.
	raw, err := codec.Marshal(a, codec.Tony)
	if err != nil {
		t.Fatal(err)
	}
	var back delivery.Review
	if err := codec.UnmarshalStrict(raw, &back, codec.Tony); err != nil || !reflect.DeepEqual(back, a) {
		t.Errorf("the review %+v came back %+v (%v) from %s", a, back, err, raw)
	}
}
