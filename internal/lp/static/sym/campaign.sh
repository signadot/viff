#!/bin/sh
# Tries the evaluator on generated functions from other seeds than the one
# checked in. From lp/static:  sh sym/campaign.sh 2 3 4
set -e
keep=$(mktemp)
cp sym/symtest/gen.go "$keep"
trap 'cp "$keep" sym/symtest/gen.go; rm -f "$keep"' EXIT
for seed in "$@"; do
	go run ./sym/symtest/gen -seed "$seed" -n "${SYM_N:-30}" | gofmt > sym/symtest/gen.go.new
	mv sym/symtest/gen.go.new sym/symtest/gen.go
	if go test -count=1 -timeout 60m -run TestGenerated ./sym/ > /tmp/sym-seed-$seed.txt 2>&1; then
		echo "seed $seed: ok"
	else
		echo "seed $seed: FAILED"
		grep "_test.go" /tmp/sym-seed-$seed.txt | head -5
	fi
done
