#!/usr/bin/env bash
#
# check-json.sh — fail if non-test code imports encoding/json outside the allowlist.
#
# viff's representation is tony, rendered through package codec. A stray encoding/json is
# how that quietly stops being true: it does not fail, it just produces a document in the
# wrong dialect, or silently fails to parse one — which is exactly how a client hung
# and how a claim epoch came back 0 during the migration. Both were a client
# hard-coding a decoder for a body it did not own.
#
set -euo pipefail
cd "$(cd "$(dirname "$0")/.." && pwd)"

# PERMANENT exceptions, and every one of them is the SAME exception: a foreign wire format
# that is not viff's to re-render, at the edge of the process that speaks it.
#   pkg/runner/runnerd/viff/llm.go
#                            — the OpenAI chat-completions schema.
#   pkg/runner/runnerd/viff/anthropic.go
#                            — Anthropic's Messages schema, translated to and from the driver's
#                              conversation. The JSON stops at that file too.
#   pkg/codec/codec.go       — json.Number, in AsInt64. codec is where formats live.
#   pkg/runner/runnerd/viff/modeltest/model.go
#                            — the same two schemas, served: the scripted model tests run
#                              tasks against. The JSON stops at that file too.
#   pkg/io/slack/*.go        — Slack's Web API and its signed event envelopes.
#   pkg/io/linear/*.go       — Linear's GraphQL responses and its signed webhook bodies.
#   pkg/io/github/*.go       — GitHub's REST responses.
#   internal/flowview/serve.go — what the page of `viff view` reads, which is a browser's script.
#   pkg/runner/runnerd/codex/rpc.go
#                            — the codex app-server protocol: JSON-RPC over the process's stdio.
#                              The JSON stops at that file, and what leaves it is typed Go
#                              values the agent (codex.go) reads.
#   pkg/runner/runnerd/claude/wire.go
#                            — Claude Code's stream protocol: one JSON message per line over the
#                              process's stdio, control requests both ways and the MCP server
#                              this side serves inside it. The JSON stops at that file too.
#   pkg/runner/runnerd/delivery/github.go
#                            — GitHub's pull-request endpoints, the one forge write a runner
#                              makes that is not a ref. Same exception as source/github: the
#                              JSON stops at that file, and what leaves it is a tool result.
#   pkg/runner/runnerd/mcpclient/*.go
#                            — the MCP wire, as the SDK types it: a call's arguments go to the
#                              server as JSON (json.RawMessage) and its tools' schemas come back
#                              as JSON. The JSON stops at that package: what leaves it is tony
#                              structure (ir.Node) and text, which delivery reads.
#   pkg/idptest/idp.go
#                            — OpenID Connect's wire format, served: the identity provider the
#                              tests point a viff instance and a CLI at. Discovery documents, key sets
#                              and tokens are JSON by specification, and the JSON stops at that
#                              file: a test holds a token as a string and claims as a map.
#   internal/viffd/issuer.go        — the same wire format, issued: viff's own discovery document, key
#                              set and the tokens it signs, which a relying party outside viff
#                              reads as the specification writes them.
#   internal/lp/*.go         — the proof trace: the events code built with the proof tag reports,
#                              one JSON object a line in a file of its own, which the same
#                              package reads back to check a run against its model. No viff
#                              surface: nothing serves it and no client reads it.
#   scripts/gensystems/main.go
#                            — docs/_data/systems.json, the systems' facts as the docs site's
#                              build reads its data: JSON by that build's convention. It is
#                              generated from the tony documents, which stay the source.
#
# The source connectors are the shape to copy: JSON stops at the
# package boundary. What they hand back is an entity.Payload, and what they serve is rendered
# by codec like everything else — so no viff surface acquires a second dialect from this.
allow='pkg/runner/runnerd/viff/llm\.go|pkg/runner/runnerd/viff/anthropic\.go|pkg/runner/runnerd/viff/modeltest/model\.go|pkg/codec/codec.go|pkg/io/slack/[a-z]+\.go|pkg/io/linear/[a-z]+\.go|pkg/io/github/[a-z]+\.go|pkg/runner/runnerd/delivery/github\.go|pkg/runner/runnerd/codex/rpc\.go|pkg/runner/runnerd/claude/wire\.go|pkg/runner/runnerd/mcpclient/[a-z]+\.go|pkg/idptest/idp\.go|internal/viffd/issuer\.go|internal/lp/[a-z_]+\.go|scripts/gensystems/main\.go|internal/flowview/serve\.go'

# git ls-files, not a filesystem walk: the tree carries untracked worktree copies and
# scratch dirs, and a guard that trips on those is a guard people learn to ignore.
offenders=$(git ls-files '*.go' \
  | grep -v '_test.go' \
  | grep -vE "^($allow)$" \
  | xargs grep -l $'^\t"encoding/json"$' 2>/dev/null || true)

if [ -n "$offenders" ]; then
  echo "encoding/json imported outside the allowlist:" >&2
  echo "$offenders" | sed 's/^/  /' >&2
  echo >&2
  echo "viff renders through package codec. If this file genuinely owns a foreign wire" >&2
  echo "format, add it to the allowlist in scripts/check-json.sh with the reason." >&2
  exit 1
fi
echo "encoding/json is confined to the allowlist"
