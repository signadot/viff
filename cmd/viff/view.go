package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/scott-cotton/cli"

	"go.viff.dev/viff/internal/flowview"
	"go.viff.dev/viff/pkg/client"
	"go.viff.dev/viff/pkg/codec"
)

// `viff view` draws the charters a viff runs as a flow, in a browser, and the runs going through
// them. `viff tui` draws one charter's rules in the terminal; this one follows what a rule writes
// into the rules that read it, across all of them.
//
// IT IS A CLIENT, as `viff tui` is: it reads GET /charter and GET /state as the configured user,
// and writes nothing. It listens on this machine alone, since whoever opens the page sees what
// the person who started it may see.

type viewConfig struct {
	*cli.Command
	Port int    `cli:"name=port desc='the port of the page, on this machine alone; 0 takes a free one' default=9799"`
	File string `cli:"name=file aliases=f desc='a charter file to draw, before it is installed, instead of what the viff runs'"`
}

func viewCmd() *cli.Command {
	cfg := &viewConfig{Port: 9799}
	opts, err := cli.StructOpts(cfg)
	if err != nil {
		panic(err)
	}
	return cli.NewCommandAt(&cfg.Command, "view").
		WithSynopsis("view — the charters as a flow in a browser, live: all of them, or the ones at and under an address (steps) [--file <charter>] [--port 9799]").
		WithOpts(opts...).
		WithRun(cfg.run)
}

func (cfg *viewConfig) run(cc *cli.Context, args []string) error {
	args, err := cfg.Parse(cc, args)
	if err != nil {
		return err
	}
	if cfg.File != "" && len(args) > 0 {
		return fmt.Errorf("%w: view draws a file or an address, not both", cli.ErrUsage)
	}
	src := &flowview.Source{Client: viewClient(), From: g.Addr, File: cfg.File, Viff: viffWords(os.Args[0])}
	if cfg.File != "" {
		src.From = cfg.File
	} else if src.Under, err = charterPath(args); err != nil {
		return err
	}
	if err := src.Check(); err != nil {
		return err
	}
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port))
	if err != nil {
		return err
	}
	fmt.Fprintf(cc.Out, "http://%s\n", l.Addr())
	srv := &http.Server{Handler: flowview.Handler(src), ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(cc.Go, os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.Serve(l); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// viewClient is the client every command has, but for two things: it asks for tony, since the answer
// is read here and --ofmt is for what a command prints, and it gives up on a viff that does not
// answer, so that the page can say so.
func viewClient() *client.Client {
	c := apiClient()
	c.Accept = codec.Tony
	c.HTTP = &http.Client{Transport: viff.Transport, Timeout: readTimeout}
	return c
}

// viffWords is how another shell on this machine runs this viff against the same address. Who it
// acts as is that shell's own to say, as for any command.
func viffWords(me string) []string {
	if strings.ContainsRune(me, filepath.Separator) {
		if at, err := filepath.Abs(me); err == nil {
			me = at
		}
	}
	return []string{me, "--addr", g.Addr}
}
