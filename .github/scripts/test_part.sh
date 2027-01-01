#!/usr/bin/env bash
# Runs one part of the tests of a package, so the parts run at the same time in jobs of their own.
# Usage: test_part.sh PART PARTS PACKAGE [flags of go test to build with, as -race]
# The tests are dealt one by one, in the order of the package: every test is in one part, the
# ones added later too.
set -euo pipefail

part="$1"
parts="$2"
package="$3"
shift 3
if ! [ "$part" -ge 1 ] || ! [ "$part" -le "$parts" ]; then
  echo "part $part of $parts?" >&2
  exit 2
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
program="$work/part.test$(go env GOEXE)"
go test -c -o "$program" "$@" "$package"

# as go test does, the tests run in the folder of their package
cd "$(go list -f '{{.Dir}}' "$package")"
"$program" -test.list '.*' | tr -d '\r' | grep -E '^(Test|Example|Fuzz)' > "$work/all.txt"
awk -v part="$part" -v parts="$parts" 'NR % parts == part % parts' "$work/all.txt" > "$work/names.txt"
echo "$(wc -l < "$work/names.txt") of the $(wc -l < "$work/all.txt") tests of $package"
if [ -n "${TEST_PART_LIST:-}" ]; then
  cat "$work/names.txt"
  exit 0
fi
"$program" -test.paniconexit0 -test.timeout "${TEST_TIMEOUT:-30m}" -test.run "^($(paste -sd '|' "$work/names.txt"))\$"
