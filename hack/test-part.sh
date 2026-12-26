#!/usr/bin/env bash
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

# Runs one part of a package's tests: make test-envtest, make test-sqlite
# and make test-postgres with PART have go test call it (-exec) with each
# package's test program and the program's flags.
#
#   make test-sqlite PART=2/5      # the second of five parts
#
# The parts take the tests by turns, in the order in which the program lists
# them: part 2 of 5 runs the 2nd, the 7th, the 12th and so on. So a new test
# is in a part by itself, and the five parts together are every test once.

set -euo pipefail

if ! [[ $1 =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
  echo "PART=$1: want which part of how many, as in PART=2/5" >&2
  exit 2
fi
part=${BASH_REMATCH[1]} parts=${BASH_REMATCH[2]}
shift

# -test.short: the packages that have a store for all their tests start none
# for the list. A list that is empty, or has more than names in it, is
# refused: a test could be missing in it, and then no part would run it.
names=$("$1" -test.short -test.list .)
if other=$(grep -vE '^(Test|Fuzz|Example|Benchmark)[^[:space:]]*$' <<<"$names"); then
  echo "$1 -test.short -test.list . has to write the names of its tests and nothing else (see its TestMain), and wrote: '$other'" >&2
  exit 1
fi
mine=$(awk -v part="$part" -v parts="$parts" '/^(Test|Fuzz|Example)/ && n++ % parts == part - 1' <<<"$names" | paste -sd '|' -)
exec "$@" -test.run "^($mine)\$"
