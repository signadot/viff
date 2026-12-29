package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"go.viff.dev/viff/pkg/io/argocd"
)

// The Argo CD source: an API token and a set of projects.
func argocdMain(args []string) error {
	fs := flag.NewFlagSet("argocd", flag.ExitOnError)
	var c common
	c.bind(fs)
	var projects strs
	url := fs.String("url", os.Getenv("ARGOCD_URL"), "the Argo CD server, e.g. https://argocd.example.com")
	fs.Var(&projects, "project", "an AppProject to reflect the applications of (repeatable)")
	ca := fs.String("ca-file", os.Getenv("ARGOCD_CA_FILE"), "a PEM file of the authority that signed the server's "+
		"certificate, for one the system does not already trust (ARGOCD_CA_FILE)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cl, err := trusting(*ca)
	if err != nil {
		return err
	}
	src, err := argocd.New(context.Background(), argocd.Config{
		URL: *url, Token: secret("ARGOCD_TOKEN"), Projects: projects, Root: c.root, HTTP: cl,
	})
	if err != nil {
		return err
	}
	log.Printf("reflecting Argo CD projects %s", strings.Join(src.Projects(), ", "))
	return c.serve(src.Root(), src, map[string]http.Handler{
		"POST /argocd/webhook": src.Webhook(webhookSecret("ARGOCD_WEBHOOK_SECRET"), c.hinter()),
	})
}

// trusting is a client that trusts the authorities in file beside the system's, or nil, a
// source's own default, where there is no file.
func trusting(file string) (*http.Client, error) {
	if file == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("-ca-file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("-ca-file: %s holds no PEM certificate", file)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	return &http.Client{Transport: tr, Timeout: 60 * time.Second}, nil
}

// webhookSecret reads what a source checks its deliveries with, and says what its absence costs.
func webhookSecret(name string) string {
	s := secret(name)
	if s == "" {
		log.Printf("no %s: the webhook will refuse deliveries, and only viff's periodic resync "+
			"will converge", name)
	}
	return s
}
