#!/usr/bin/env bash
# Steps of .github/workflows/ios.yml that are too long to read inline. Run from the repository root, in a job (RUNNER_TEMP set).
#
#   scripts/ios-ci.sh resolve SCHEME                 Swift packages, three tries
#   scripts/ios-ci.sh ui-tests UDID [SELECT...]      the ui-tests shard: build, test, then the failed tests once more on a fresh simulator
#   scripts/ios-ci.sh ui-summary SHARD               counts, failures and flakes of the run above (log, step summary, summary.json)
#
# Why the second run (Nov 27 to Dec 11, 2026: 19 of 48 iOS runs red, almost all UI shards): a test that hangs is killed at its 4-minute
# allowance and xcodebuild's own retry (-retry-tests-on-failure) runs it again on the same simulator, where it hangs again; and a test runner
# that "crashed while preparing to run tests" or "timed out waiting for AX loaded notification" fails the whole shard before any test ran. The same tests
# pass in other runs. So the shard's failed tests (at most MAX_AGAIN of them; more is a real break) or, when no test ran at all, the whole
# shard, run once more on the same simulator erased and booted again, and that run decides. A test rescued this way is named as a flake.
set -uo pipefail

MAX_AGAIN=5
# A whole-shard rerun only when the first try died early: the shard is about 20 minutes and the step has 42.
WHOLE_AGAIN_BEFORE_S=900

tmp=${RUNNER_TEMP:?RUNNER_TEMP is not set}
first="$tmp/ui.xcresult"
again="$tmp/ui-again.xcresult"

resolve() {
  # MapLibre is a binary download from a GitHub release: on Dec 1 every iOS job failed on it for an hour (HTTP 618). Same derived data as the
  # build that follows, so it finds the packages in place.
  local scheme=$1 i
  for i in 1 2 3; do
    xcodebuild -resolvePackageDependencies -project ios/Rivolt.xcodeproj -scheme "$scheme" -derivedDataPath "$tmp/dd" -quiet && return 0
    echo "package resolution failed (try $i of 3)"
    [ "$i" = 3 ] || sleep 30
  done
  return 1
}

# Boots UDID and waits until it is fully up (bootstatus -b boots it when it is not).
boot() { xcrun simctl bootstatus "$1" -b >/dev/null; }

ui_tests() {
  local udid=$1; shift
  local common=(-project ios/Rivolt.xcodeproj -scheme RivoltUITests -destination "id=$udid" -derivedDataPath "$tmp/dd"
    CODE_SIGN_STYLE=Manual CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM= -quiet)
  local run=(-test-timeouts-enabled YES -default-test-execution-time-allowance 240 -maximum-test-execution-time-allowance 240
    -retry-tests-on-failure -test-iterations 2)

  # Start the boot now so it runs beside the build; the tests then start on a device that is up, not one xcodebuild boots under them.
  # In the background: simctl boot waits for the device, and a first boot on a GitHub runner took 5 minutes in front of the build (Dec 11).
  xcrun simctl boot "$udid" >/dev/null 2>&1 &
  resolve RivoltUITests || return 1
  xcodebuild build-for-testing "${common[@]}" || return 1
  boot "$udid" || return 1

  local rc=0
  rm -rf "$first" "$again"
  xcodebuild test-without-building "${common[@]}" "${run[@]}" -resultBundlePath "$first" "$@" || rc=$?
  [ "$rc" = 0 ] && return 0

  local failed total n
  failed=$(xcrun xcresulttool get test-results tests --path "$first" --compact 2>/dev/null \
    | jq -r '.. | objects | select(.nodeType? == "Test Case" and .result? == "Failed") | .nodeIdentifier // empty' | grep / | sort -u)
  total=$(xcrun xcresulttool get test-results summary --path "$first" --compact 2>/dev/null | jq -r '.totalTestCount // 0' 2>/dev/null)
  n=$(grep -c . <<<"$failed")
  local select=()
  if [ "$n" -ge 1 ] && [ "$n" -le "$MAX_AGAIN" ]; then
    while read -r id; do select+=("-only-testing:RivoltUITests/${id%()}"); done <<<"$failed"
    echo "::warning::$n UI test(s) failed; running them once more on a fresh simulator: $(paste -sd, - <<<"$failed")"
  elif [ "$n" = 0 ] && [ "${total:-0}" = 0 ] && [ "$SECONDS" -lt "$WHOLE_AGAIN_BEFORE_S" ]; then
    select=("$@")
    echo "::warning::no UI test ran (the test runner died before the first one); running the shard once more on a fresh simulator"
  else
    echo "$n UI test(s) failed of ${total:-?}; not running them again (more than $MAX_AGAIN, or the shard died too late to start over)"
    return "$rc"
  fi
  printf '%s\n' "$failed" > "$tmp/again.txt"
  xcrun simctl shutdown "$udid" 2>/dev/null || true
  xcrun simctl erase "$udid" || return "$rc"
  boot "$udid" || return "$rc"
  xcodebuild test-without-building "${common[@]}" "${run[@]}" -resultBundlePath "$again" "${select[@]}"
}

# The summary of one bundle into $2 (JSON), printed with its failures and any runner-level problem. Fails when the bundle cannot be read.
report() {
  local bundle=$1 out=$2
  if ! xcrun xcresulttool get test-results summary --path "$bundle" --compact > "$out" 2>/dev/null; then
    echo "the result bundle $(basename "$bundle") could not be read (xcodebuild died before finishing it?)"; ls -la "$bundle" 2>/dev/null || true
    rm -f "$out"; return 1
  fi
  jq '{result, totalTestCount, passedTests, failedTests, skippedTests}' "$out"
  jq -r '.testFailures[]? | "FAILED \(.testIdentifierString // .testName): \(.failureText)"' "$out"
  # Anything not Passed or Skipped in the test tree.
  xcrun xcresulttool get test-results tests --path "$bundle" --compact \
    | jq -r '.. | objects | select(.nodeType? == "Test Case" and (.result? != "Passed") and (.result? != "Skipped")) | "case \(.result // "no result"): \(.nodeIdentifier // .name)"' || true
  # Build and runner-level problems (crash, launch failure, timeout) that belong to no single test.
  xcrun xcresulttool get build-results --path "$bundle" --compact \
    | jq -r '(.errors[]?, (.warnings[]? | select(.message | test("crash|timed out|Timed out|failed to launch|Failed to launch|Lost connection")))) | "runner: \(.message)"' || true
}

# Tests that failed a first repetition and passed the retry (-retry-tests-on-failure), one per line.
retried() {
  xcrun xcresulttool get test-results tests --path "$1" --compact 2>/dev/null \
    | jq -r '.. | objects | select(.nodeType? == "Test Case" and .result? == "Passed" and ([.. | objects | select(.nodeType? == "Repetition" and .result? == "Failed")] | length) > 0) | .nodeIdentifier // .name' || true
}

ui_summary() {
  local shard=$1 s1="$tmp/summary-first.json" s2="$tmp/summary-again.json" sum="$tmp/summary.json"
  local have1=0 have2=0
  rm -f "$sum" "$tmp/rescued.txt"
  report "$first" "$s1" && have1=1
  if [ -e "$again" ]; then
    echo "-- once more, on a fresh simulator:"
    report "$again" "$s2" && have2=1
  fi
  if [ "$have1" = 1 ] && [ "$have2" = 1 ] && [ -s "$tmp/again.txt" ]; then
    # The second run had only the first run's failures: they replace those, the rest of the first run stands.
    jq -s '.[0] + {passedTests: (.[0].passedTests + .[1].passedTests), failedTests: .[1].failedTests, result: .[1].result}' "$s1" "$s2" > "$sum"
    xcrun xcresulttool get test-results tests --path "$again" --compact \
      | jq -r '.. | objects | select(.nodeType? == "Test Case" and .result? == "Passed") | .nodeIdentifier // .name' > "$tmp/rescued.txt" || true
  elif [ "$have2" = 1 ]; then
    cp "$s2" "$sum"   # the whole shard ran again
  elif [ "$have1" = 1 ]; then
    cp "$s1" "$sum"
  else
    exit 1
  fi
  local total
  total=$(jq -r '.totalTestCount' "$sum")
  if [ "${total:-0}" -lt 1 ]; then echo "no UI tests ran"; exit 1; fi
  # Flakes: a pass for the job, named here and in the job summary so the flaky list can be counted run by run.
  { retried "$first"; [ -e "$again" ] && retried "$again"; } | sort -u > "$tmp/retried.txt"
  if [ -s "$tmp/retried.txt" ]; then echo "passed on retry: $(paste -sd, "$tmp/retried.txt")"; fi
  if [ -s "$tmp/rescued.txt" ]; then echo "passed on a fresh simulator: $(paste -sd, "$tmp/rescued.txt")"; fi
  {
    echo "### iOS UI tests ($shard)"
    jq -r '"\(.passedTests) passed, \(.failedTests) failed, \(.skippedTests) skipped (\(.totalTestCount) total)"' "$sum"
    if [ -s "$tmp/retried.txt" ]; then echo; echo "Passed on retry (flaky):"; sed 's/^/- /' "$tmp/retried.txt"; fi
    if [ -s "$tmp/rescued.txt" ]; then echo; echo "Failed, then passed on a fresh simulator (flaky):"; sed 's/^/- /' "$tmp/rescued.txt"; fi
  } >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
}

cmd=${1:-}; shift || true
case "$cmd" in
  resolve) resolve "$@" ;;
  ui-tests) ui_tests "$@" ;;
  ui-summary) ui_summary "$@" ;;
  *) sed -n '2,7p' "$0" >&2; exit 2 ;;
esac
