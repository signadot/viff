// Command iod serves viff's reflection contract for the systems viff ships a connector
// for: a git repository (or a mirror of a remote one), the issues `git issue` keeps inside
// one, a Slack workspace, a Linear team, a set of GitHub repositories, Argo CD's applications.
//
//	iod git       -addr :9801 -repo viff=/src/viff
//	iod git       -addr :9801 -mirror https://github.com/signadot/viff.git -state /repos
//	iod git-issue -addr :9801 -repo viff=/src/viff
//	iod slack     -addr :9801            # SLACK_BOT_TOKEN in the environment
//	iod linear    -addr :9801 -team ENG  # LINEAR_API_KEY in the environment
//	iod github    -addr :9801 -repo signadot/viff   # GITHUB_TOKEN in the environment
//	iod argocd    -addr :9801 -url https://argocd.example.com -project web   # ARGOCD_TOKEN
//
// Then install it, from anywhere that can reach viff:
//
//	viff iod add build-host http://localhost:9801 -root git
//	viff iod
//
// WHY THIS IS A SECOND BINARY, and not three subcommands of `viff`: a source is a program
// somebody deploys, and the whole argument for the seam is that viff does not have to be
// built with one. Folding Slack and Linear into the engine would make viff the connector
// monolith — every API's wire format, every credential's failure mode, in the binary that runs
// everybody's triggers. They ride in the same IMAGE, which is a bag of binaries and costs
// nothing; they do not ride in the same process.
//
// To reflect a system that is not one of these, copy
// docs/reference/examples/io/main.go, which is the smallest program that serves the same
// contract. Nothing here is privileged: these are ordinary external sources that happen to be
// maintained in this tree.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"go.viff.dev/viff/internal/adminface"
	"go.viff.dev/viff/pkg/client"
	"go.viff.dev/viff/pkg/entity"
	viffio "go.viff.dev/viff/pkg/io"
	viffiod "go.viff.dev/viff/pkg/io/iod"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("iod: ")
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "git":
		err = gitMain(args)
	case "git-issue":
		err = gitIssueMain(args)
	case "slack":
		err = slackMain(args)
	case "linear":
		err = linearMain(args)
	case "github":
		err = githubMain(args)
	case "argocd":
		err = argocdMain(args)
	case "-h", "--help", "help":
		usage()
	default:
		log.Printf("no such source %q", cmd)
		usage()
	}
	if err != nil {
		log.Fatal(err)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `iod serves one external system as a viff instance Source.

  iod git       [flags]   a git repository, or a mirror of a remote one
  iod git-issue [flags]   the issues `+"`git issue`"+` keeps inside one
  iod slack     [flags]   a Slack workspace (SLACK_BOT_TOKEN, SLACK_SIGNING_SECRET)
  iod linear    [flags]   Linear teams (LINEAR_API_KEY, LINEAR_WEBHOOK_SECRET)
  iod github    [flags]   GitHub repositories (GITHUB_TOKEN, GITHUB_WEBHOOK_SECRET)
  iod argocd    [flags]   Argo CD applications (ARGOCD_TOKEN, ARGOCD_WEBHOOK_SECRET)

`)
	os.Exit(2)
}

// common is what every source is served with: where to listen, how often it will really answer,
// and where its own deliveries turn into hints.
type common struct {
	addr        string
	adminAddr   string
	minInterval time.Duration
	hintURL     string
	root        string

	// The out half's three, shared because every connector that acts needs the same three and
	// none of them is its own: which viff to read what is asked of it, who to be while doing
	// it, and how often to look.
	viffAddr string
	as       string
	every    time.Duration
	// tokenFile is where this iod's own credential is: the token its runtime gave it, read on
	// every request since a kubelet rotates the file. Empty, the iod is whoever -as says.
	tokenFile string
}

func (c *common) bind(fs *flag.FlagSet) {
	fs.StringVar(&c.addr, "addr", envOr("SOURCED_ADDR", ":9801"),
		"address to serve the reflection contract on")
	fs.DurationVar(&c.minInterval, "min-interval", 0,
		"answer from the last reflection when asked again inside this window — the source's "+
			"own rate limit, since viff's resync interval is a constant and an API budget is not")
	fs.StringVar(&c.root, "root", "",
		"the slice this source writes, defaulting to the connector's own name. More than one "+
			"source gets deployed and the partition between them is drawn by whoever runs them; "+
			"two deployments sharing a root need only disjoint claims, and one that wants no "+
			"coordination at all takes a root of its own — two roots are disjoint on the "+
			"first segment. It is also how a second instance of the same product gets a slice "+
			"that is not confused with the first")
	fs.StringVar(&c.adminAddr, "admin-addr", envOr("SOURCED_ADMIN_ADDR", ""),
		"admin/pprof listen address, or off to disable (default: the -addr port + 1)")
	fs.StringVar(&c.hintURL, "hint-url", os.Getenv("VIFF_HINT_URL"),
		"viff's hint route for THIS registration (http://viff:9797/iods/<name>/hint); "+
			"without it, deliveries are received and dropped and only the resync net converges")
	fs.StringVar(&c.viffAddr, "viff-addr", os.Getenv("VIFF_ADDR"),
		"the viff instance the out half reads and writes, host:port (default: the host of -hint-url)")
	fs.StringVar(&c.as, "as", "", "the principal the out half reads and writes as "+
		"(default: agent:<root>-iod, as `viff iod add` grants)")
	fs.DurationVar(&c.every, "out-every", 5*time.Second,
		"how often the out half reads what is asked of it")
	fs.StringVar(&c.tokenFile, "token-file", os.Getenv("VIFF_TOKEN_FILE"),
		"the file holding this iod's own credential toward viff: on Kubernetes the pod's "+
			"projected service-account token (auth.iod in viff's config). Read on every request, "+
			"since the kubelet rotates it. Without it the iod is whoever -as says")
}

// bearer is how this iod proves who it is: the token in -token-file, read fresh each time, or
// nothing, in which case it names itself.
func (c *common) bearer() client.BearerFunc {
	if c.tokenFile == "" {
		return nil
	}
	file := c.tokenFile
	return func(context.Context) (string, error) {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("this iod's credential: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
}

// viff is where the out half reads and writes: what -viff-addr says, or the host the hint url
// already names, so a deployment says where viff is once.
func (c *common) viff() string {
	if c.viffAddr != "" {
		return c.viffAddr
	}
	if c.hintURL != "" {
		if u, err := url.Parse(c.hintURL); err == nil {
			return u.Host
		}
	}
	return ""
}

// principal is who the out half acts as: what -as says, or the iod of its root — the connector's
// own name, or -root's where it is given — since that is the principal `viff iod add` writes the
// out half's grants for (`agent:slack-iod`, `agent:<root>-iod`).
func (c *common) principal(root string) string {
	if c.as != "" {
		return c.as
	}
	return "agent:" + root + "-iod"
}

// registration is the name viff installed this iod under, read off the hint url, which is the one
// place a deployment already spells it (`http://viff:9797/iods/<name>/hint`). Empty when there is
// no hint url, and then a pass is done and not reported — which is the honest outcome, since
// nothing here can invent the name the registration was given.
func (c *common) registration() string {
	if c.hintURL == "" {
		return ""
	}
	u, err := url.Parse(c.hintURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 2 && parts[0] == "iods" {
		return parts[1]
	}
	return ""
}

// outHalf starts one pass loop per place, and answers them for whatever else needs to kick one.
//
// THE ROOT IS THE SOURCE'S, not the -root flag's: the source's Root, which is -root where it is
// given and the connector's own name where it is not. The flag alone is usually empty, and
// `agent:-iod` is a principal the install writes no grants for.
func (c *common) outHalf(ctx context.Context, root string, sink viffio.Sink, places []entity.Ref, viff *client.Client) ([]*viffio.Out, error) {
	addr := c.viff()
	if addr == "" {
		return nil, fmt.Errorf("-out needs the viff instance it reads and writes: -viff-addr, VIFF_ADDR or -hint-url")
	}
	if viff == nil {
		viff = c.outClient(root)
	}
	outs := make([]*viffio.Out, 0, len(places))
	for _, place := range places {
		o := viffio.NewOut(sink, place, viff, log.Printf).Reporting(c.registration())
		go o.Run(ctx, c.every)
		outs = append(outs, o)
		log.Printf("%s out: doing what is asked under %s, as %s, reading %s every %s",
			root, place, c.principal(root), addr, c.every)
	}
	return outs, nil
}

// outClient is the client the out half reads and writes the viff instance with, as this iod: its bearer
// where it has one (-token-file), its name otherwise. One per process; a sink that reads the viff instance
// itself is handed the same one.
func (c *common) outClient(root string) *client.Client {
	return client.NewAs(c.viff(), c.principal(root), c.bearer())
}

// serve mounts the contract and whatever delivery routes this source owns, and runs.
//
// The contract is mounted at "/" and the delivery routes over it: iod's own handler 404s
// what it does not serve, which is the answer a client reads as "whatever is at this url, it
// does not serve this contract" — so mounting it as the fallback keeps that true for
// everything except the routes named here.
func (c *common) serve(root string, src viffio.Source, routes map[string]http.Handler) error {
	// The admin face, for the same reason viffd has one: a source that has stopped
	// answering is a source whose goroutines are the whole question, and `kubectl logs` on a
	// wedged reflection says nothing at all. Started before the contract is mounted.
	adm, err := adminface.Start(adminface.Spec{
		Name: "iod " + root, Addr: c.adminAddr, Serve: c.addr, Log: log.Printf,
	})
	if err != nil {
		return err
	}
	defer adm.Close()
	adm.SetAddrs(adminface.Addr{Name: "source", Addr: c.addr})

	src = viffio.Throttle(src, c.minInterval)
	mux := http.NewServeMux()
	mux.Handle("/", viffiod.New(src).Handler())
	for pattern, h := range routes {
		mux.Handle(pattern, h)
	}
	log.Printf("%s iod on %s — install it with: viff iod add <name> %s -root %s",
		root, c.addr, dialable(c.addr), root)
	if c.hintURL == "" && len(routes) > 0 {
		log.Printf("no -hint-url: deliveries will be verified and dropped, and only viff's " +
			"periodic resync will converge")
	}
	return http.ListenAndServe(c.addr, mux)
}

// dialable turns a listen address into the url to install, which is a guess wherever the
// address does not name a host — `:9801` is every interface, and only the operator knows which
// of them viff can reach. Said as `<host>` rather than as `localhost`, because a line that
// prints a url which happens not to work is worse than one that says what it does not know.
func dialable(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return "http://<host>" + addr
	}
	return "http://" + addr
}

// hinter is what a delivery endpoint calls once it has decided which refs went stale.
func (c *common) hinter() viffio.Hinter {
	if c.hintURL == "" {
		return func(context.Context, ...entity.Ref) {}
	}
	return viffio.Hints(c.hintURL, log.Printf)
}

// secret reads a credential from the environment and nowhere else.
//
// NOT A FLAG, and this is the one place that matters: a flag is in the pod spec, in `ps`, and
// in whatever shell history deployed it, while an env var comes from a Secret the cluster
// already knows how to hold. The three sources here differ in exactly one thing — whether they
// need one of these — and that difference is why two of them cannot live inside viff.
func secret(name string) string { return os.Getenv(name) }

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// strs collects a repeatable string flag, and splits one on commas.
//
// Both spellings, because both callers are real: a person types `-team ENG -team OPS`, and a
// deployment interpolates one env value into one argument (`-team $[linearTeams]`) — a k8s
// command is a fixed list, so a repeated flag would mean a repeated patch per element.
type strs []string

func (s strs) String() string { return strings.Join(s, ",") }

func (s *strs) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}
