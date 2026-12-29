// Package flowview serves the page `viff view` opens: charters drawn as a flow (charterflow), and
// how far each subject has got. It reads and never writes.
package flowview

import (
	_ "embed"
	"encoding/json"
	"net"
	"net/http"

	"go.viff.dev/viff/internal/charterflow"
)

// page is built from web/flow by `make flow-page`. The licences of what is bundled in it are in a
// comment at its end.
//
//go:embed page.html
var page []byte

type view struct {
	From  string             `json:"from"`
	Live  bool               `json:"live"`
	Nodes []charterflow.Node `json:"nodes"`
	Edges []charterflow.Edge `json:"edges"`
	Runs  []run              `json:"runs"`
}

// Handler serves the page and what it reads.
func Handler(src *Source) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; font-src data:; img-src data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Write(page)
	})
	mux.HandleFunc("GET /view", func(w http.ResponseWriter, r *http.Request) {
		f, runs, err := src.now()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		v := view{From: src.From, Live: src.File == "", Nodes: f.Nodes, Edges: f.Edges, Runs: append([]run{}, runs...)}
		for i, r1 := range v.Runs {
			if r1.Subject == r.URL.Query().Get("run") {
				v.Runs[i].Facts = facts(src.record(r1.Subject))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(v)
	})
	return local(mux)
}

// local answers only a request made to this machine by its own name, so a page elsewhere whose
// name was pointed here reads nothing.
func local(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "viff view answers on localhost only", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
