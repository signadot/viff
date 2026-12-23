package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"strings"

	"go.viff.dev/viff/pkg/io/unthread"
)

// The Unthread source: a credential and a set of projects. It converges on viff's pass of every
// minute alone: it has no webhook and no out half, and its key only reads.
func unthreadMain(args []string) error {
	fs := flag.NewFlagSet("unthread", flag.ExitOnError)
	var c common
	c.bind(fs)
	var specs strs
	fs.Var(&specs, "project", "a project to reflect, <name>=<uuid>, under the name given "+
		"(repeatable; at least one)")
	closed := fs.Int("closed", unthread.DefaultClosed,
		"closed conversations kept per project, the most recently closed first")
	maxOpen := fs.Int("max-open", unthread.DefaultMaxOpen,
		"refuse a project with more open conversations than this, rather than answer partially "+
			"for a slice the answer claims to cover completely")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *closed < 1 || *maxOpen < 1 {
		return errors.New("-closed and -max-open are at least 1")
	}
	var projects []unthread.Project
	for _, s := range specs {
		p, err := unthread.ParseProject(s)
		if err != nil {
			return err
		}
		projects = append(projects, p)
	}
	src, err := unthread.New(context.Background(), unthread.Config{
		Root:     c.root,
		Key:      secret("UNTHREAD_API_KEY"),
		Projects: projects,
		Closed:   *closed,
		MaxOpen:  *maxOpen,
	})
	if err != nil {
		return err
	}
	log.Printf("reflecting Unthread projects %s", strings.Join(src.Projects(), ", "))
	return c.serve(src.Root(), src, nil)
}
