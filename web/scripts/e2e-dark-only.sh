#!/bin/sh
# Pull requests: writes the suite's grep titles to e2e-titles.txt and prints E2E_DARK_ONLY=<that file>, so the run
# that follows leaves out the light test of each light/dark pair (see playwright.config.ts). Run from web/.
set -eu
out="$PWD/e2e-titles.txt"
: > "$out"
E2E_LIST_TITLES="$out" npx playwright test --list > /dev/null
sort -u -o "$out" "$out"
echo "E2E_DARK_ONLY=$out"
