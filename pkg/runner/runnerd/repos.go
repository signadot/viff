package runnerd

import (
	"context"
	"fmt"
	"io"
	"strings"

	"go.viff.dev/viff/pkg/runner"
	"go.viff.dev/viff/pkg/runner/runnerd/delivery"
	"go.viff.dev/viff/pkg/runner/runnerd/workspace"
	"go.viff.dev/viff/pkg/systems"
)

// Repos is how a SubprocessHandler checks out a launch's repos and pushes from them: the git
// mirrors it keeps, the forge it fetches from, its token for that forge, and the ceilings the
// operator put over what any task may do there. A handler without it refuses a launch that
// names repos.
//
// The token never reaches a task: the task's process asks for a push over its channel (fd 5),
// and the runner pushes from its mirror (package delivery).
type Repos struct {
	Mirrors *workspace.Mirrors
	// Forge is where `owner/name` is fetched from: https://github.com, or a directory holding
	// `owner/name` repositories.
	Forge string
	// Token is the runner's token for the forge, read at each act: one from the environment, or
	// a GitHub App's installation token, which turns over every hour. Nil is right for a forge
	// on this filesystem, and refused for one over the network.
	Token delivery.Credential
	// Services is what the runner holds for the systems beyond its git token: a Linear
	// credential and a Slack bot token, which stay here as the token does (package delivery).
	Services delivery.Services
	// Ceilings is the operator's bounds on what a launch's task may do with each system the
	// runner performs, by system: its doer's offer's (runner.Offer.Systems), read again at each
	// act, whatever the task's autonomy said. Nil bounds nothing beyond the task's autonomy.
	Ceilings func(*runner.Launch) map[string]systems.Ceiling
	// ResultBudget is the bytes a read composes its result to for a launch's doer
	// (delivery.Task.ResultBudget). Nil, or 0, is delivery.DefaultResultBudget.
	ResultBudget func(*runner.Launch) int
}

// DefaultForge is where a runner fetches `owner/name` when its configuration names nowhere else.
const DefaultForge = "https://github.com"

// NewRepos is the repos a runner keeps under mirrors, fetched from forge (DefaultForge when
// empty) with token, which is read at each fetch and each act (delivery.Holds for one value).
func NewRepos(mirrors, forge string, token delivery.Credential) *Repos {
	if forge == "" {
		forge = DefaultForge
	}
	return &Repos{
		Mirrors: workspace.NewMirrors(mirrors, workspace.CredentialAuth(token)),
		Forge:   forge,
		Token:   token,
	}
}

// checkout is one task's repos, from the runner's side: its workspace, and the channel its
// pushes come back on.
type checkout struct {
	l  *runner.Launch
	ws *workspace.Workspace
	ch *delivery.Channel
}

// prepare checks a launch's repos out under dir, opens the task's channel, and starts retrying
// whatever earlier tasks were approved to push to them and did not land. The workspace's root
// is the task's working directory.
func (rs *Repos) prepare(ctx context.Context, l *runner.Launch, dir string, log io.Writer) (*checkout, error) {
	repos, err := workspace.FromLaunch(l.Repos(), rs.Forge)
	if err != nil {
		return nil, err
	}
	ws, err := rs.Mirrors.Open(ctx, l.ID, repos, dir,
		workspace.IdentityFor(l))
	// The mirrors were just fetched, so this is the cheapest place to retry: in the background,
	// because a backlog against a remote that is down must not hold up this task.
	go func() {
		for _, r := range repos {
			rs.reflect(context.Background(), r.Remote, log)
		}
	}()
	if err != nil {
		return nil, err
	}
	// A base older than upstream is the surprise worth naming: the task runs, and the log says
	// what it runs against.
	for _, w := range ws.Warnings {
		fmt.Fprintf(log, "runnerd: %s: %s\n", l.ID, w)
	}
	var ceilings map[string]systems.Ceiling
	if rs.Ceilings != nil {
		ceilings = rs.Ceilings(l)
	}
	budget := 0
	if rs.ResultBudget != nil {
		budget = rs.ResultBudget(l)
	}
	ch, err := delivery.Open(l.ID, ws, rs.Mirrors, rs.credential, rs.Services, ceilings, budget, l, log)
	if err != nil {
		_ = ws.Remove(context.Background())
		return nil, err
	}
	return &checkout{l: l, ws: ws, ch: ch}, nil
}

// settle is what happens to a task's work once its process is gone: the channel salvages what
// did not leave, and the sweep retries what was approved to. It reports whether the workspace
// is still there, the only copy of something.
func (rs *Repos) settle(c *checkout, log io.Writer) bool {
	kept := c.ch.Settle(context.Background(), c.l, false)
	for _, r := range c.ws.Repos {
		rs.reflect(context.Background(), r.Remote, log)
	}
	return kept
}

// abandon drops a checkout whose task never started.
func (c *checkout) abandon() {
	c.ch.Close()
	_ = c.ch.Child().Close()
	_ = c.ws.Remove(context.Background())
}

// ReflectAll retries, once, every push a gate approved that did not land: for a runner that
// starts with work its last run left.
func (rs *Repos) ReflectAll(ctx context.Context, log io.Writer) {
	remotes, err := rs.Mirrors.Remotes()
	if err != nil {
		fmt.Fprintf(log, "runnerd: listing mirrors: %v\n", err)
		return
	}
	for _, remote := range remotes {
		rs.reflect(ctx, remote, log)
	}
}

// reflect retries one remote's approved-but-undelivered work, and says so when it moves any.
func (rs *Repos) reflect(ctx context.Context, remote string, log io.Writer) {
	ctx, cancel := context.WithTimeout(ctx, workspace.ForgeTimeout)
	defer cancel()
	n, err := rs.Mirrors.Reflect(ctx, remote, workspace.CredentialAuth(rs.Token)(remote))
	if n > 0 {
		fmt.Fprintf(log, "runnerd: reflected %d undelivered branch(es) to %s\n", n, remote)
	}
	if err != nil {
		fmt.Fprintf(log, "runnerd: reflecting %s: %v\n", remote, err)
	}
}

// credential is what the runner's git work for a repo is done with: its token, as it is now.
// None is refused for a forge over the network, where it would reach the far side as somebody
// else's "authentication required"; and so is one that cannot be read, with why.
func (rs *Repos) credential(repo workspace.Repo) (string, error) {
	if rs.Token == nil {
		if strings.Contains(repo.Remote, "://") {
			return "", fmt.Errorf("this runner has no token for %s, so it cannot reach it", repo.Remote)
		}
		return "", nil
	}
	tok, err := rs.Token()
	if err != nil {
		return "", fmt.Errorf("this runner's token for %s: %w", repo.Remote, err)
	}
	return tok, nil
}
