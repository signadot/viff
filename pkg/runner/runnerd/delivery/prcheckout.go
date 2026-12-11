package delivery

import (
	"context"

	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
)

// prCheckout is what a task's checkout holds of a pull request, as the runner knows it, and how
// the runner reads its diff: what a read of the pull request compares with GitHub and diffs. It
// is never read back from the checkout, whose refs the task's shell can move.
type prCheckout struct {
	// recorded is the commit the runner put at the checkout's `mirror/<branch>` at open or at its
	// last fetch for the task, false where it put none there (workspace.Tree.Recorded).
	recorded func(branch string) (string, bool)
	// has is whether the runner's mirror still holds a commit (workspace.Mirrors.HasCommit).
	has func(ctx context.Context, id string) (bool, error)
	// diff is a window on the diff of two commits in the runner's mirror (workspace.Mirrors.Diff).
	diff func(ctx context.Context, base, head, path string, from, room, perLine int) (workspace.MirrorDiff, error)
	// shell is whether the task runs commands (commands.run), so a `git diff` it can run is
	// printed; fetch whether it can bring the commits into its checkout (git.fetch).
	shell, fetch bool
}
