#!/bin/sh
# Builds a reproducible, non-personal test vault for timing full index
# builds: one Markdown note per Go standard-library package, from
# `go doc -all`. About 81k words, ~30 notes, ~370 chunks with Go 1.27.
# The exact text depends on the Go toolchain version, so record
# `go version` next to any numbers. Used for ADR-0007's before/after build.
#
# Usage: scripts/bench-vault.sh <dir>
set -eu
dir=${1:?usage: scripts/bench-vault.sh <dir>}
mkdir -p "$dir"
for p in bufio bytes context encoding/json errors flag fmt io net/url os \
	path/filepath sort strconv strings sync time unicode/utf8 container/heap \
	container/list text/template regexp math/rand log/slog hash crypto/sha256 \
	encoding/csv mime archive/zip compress/gzip html/template; do
	f="$dir/$(echo "$p" | tr / -).md"
	{
		printf '# %s\n\n' "$p"
		go doc -all "$p"
	} >"$f"
done
echo "wrote $(ls "$dir" | wc -l | tr -d ' ') notes to $dir"
