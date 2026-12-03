package main

import (
	"fmt"

	"github.com/scott-cotton/cli"

	"go.viff.dev/viff/internal/lp/static"
	"go.viff.dev/viff/internal/lp/static/addr"
	"go.viff.dev/viff/internal/lp/static/report"
)

// Config is the options of lpstatic.
type Config struct {
	*cli.Command
	Dir   string `cli:"name=dir desc='the module to read' default=."`
	Tags  string `cli:"name=tags desc='build tags to read it with' default=proof"`
	Trace string `cli:"name=trace desc='a recording to set beside the reading (LP_OUT)'"`
}

// Command is the lpstatic command.
func Command() *cli.Command {
	cfg := &Config{}
	opts, err := cli.StructOpts(cfg)
	if err != nil {
		panic(err) // the tags above are wrong
	}
	return cli.NewCommandAt(&cfg.Command, "lpstatic").
		WithSynopsis("lpstatic [opts] packages...").
		WithDescription("lpstatic reads a module instrumented with internal/lp and reports, for each step of its models, what the code that takes the step may change, beside what the model says and what a recording saw.").
		WithOpts(opts...).
		WithRun(cfg.run)
}

func (cfg *Config) run(cc *cli.Context, args []string) error {
	args, err := cfg.Parse(cc, args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("%w: say which packages to read, as in ./...", cli.ErrUsage)
	}
	r, err := static.Read(static.Options{Dir: cfg.Dir, Tags: cfg.Tags, Patterns: args, Recording: cfg.Trace, Addr: addr.Default})
	if err != nil {
		return err
	}
	fmt.Fprintf(cc.Out, "%d packages, %d functions of the program's own; %d facts and %d steps declared; %d calls into lp; %d functions handed the address of a write\n\n",
		len(r.Program.Packages), len(r.Program.Code), len(r.Vocabulary.Facts), len(r.Vocabulary.Steps), len(r.Sites.All), r.Flow.Handed())
	report.Write(cc.Out, r.Program, r.Accounts, r.Findings, r.Summary, r.Breaches)
	return nil
}
