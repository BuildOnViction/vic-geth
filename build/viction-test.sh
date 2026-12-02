#!/usr/bin/env bash
# Copyright 2025 The Viction Authors
# (modifications)
# This file is part of the go-ethereum library.
#
# The go-ethereum library is free software: you can redistribute it and/or modify
# it under the terms of the GNU Lesser General Public License as published by
# the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# The go-ethereum library is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
# GNU Lesser General Public License for more details.
#
# You should have received a copy of the GNU Lesser General Public License
# along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

# Runs only the Viction unit tests. A test is a Viction test when it is either:
#   - in a Viction-only package listed in VICTION_PACKAGES (all its tests run), or
#   - declared in a *_viction_test.go or *_posv_test.go file inside an upstream
#     package (only the Test functions declared in those files run).
# Extra arguments are passed to every `go test` call, e.g. -v, -race, -count=1;
# don't pass -run, the script sets it.
#
# Usage: ./build/viction-test.sh [go test flags]

set -euo pipefail

cd "$(dirname "$0")/.."

VICTION_PACKAGES="consensus/posv internal/victionapi legacy"

failed=0
run() {
	echo ">> go test $*"
	go test "$@" || failed=1
}

is_viction_package() {
	for pkg in $VICTION_PACKAGES; do
		case "$1" in "$pkg" | "$pkg"/*) return 0 ;; esac
	done
	return 1
}

for pkg in $VICTION_PACKAGES; do
	run "$@" "./$pkg/..."
done

# Tracked plus untracked (non-ignored) files, so new tests run before they are committed.
files=$(git ls-files --cached --others --exclude-standard -- '*_viction_test.go' '*_posv_test.go')
dirs=$(for f in $files; do dirname "$f"; done | sort -u)

for dir in $dirs; do
	if is_viction_package "$dir"; then
		continue
	fi
	names=$(for f in $files; do
		if [ "$(dirname "$f")" = "$dir" ]; then cat "$f"; fi
	done | { grep -oE '^func Test[A-Za-z0-9_]*\(' || true; } | sed -e 's/^func //' -e 's/($//' | paste -sd'|' -)
	if [ -n "$names" ]; then
		run "$@" -run "^(${names})\$" "./$dir"
	fi
done

exit "$failed"
