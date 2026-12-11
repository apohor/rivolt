#!/usr/bin/env bash
# Is the iOS app at SHA one that the full iOS suite passed on main? Used by ios-testflight.yml before anything reaches TestFlight.
#
#   .github/ci/ios-main-green.sh SHA
#
# Passes when a completed ios.yml run on main (a push or a manual run: build-test, the UI shards and the iOS 26 compat run) succeeded for a
# commit whose ios/ tree is the same as SHA's. Matching the tree, not the commit: ios.yml only runs for commits that touch ios/, so the
# commit an ios-v* tag lands on usually has no run of its own, and the run that tested its app is the one for the last iOS change before it.
# Fails, naming the run to look at, when that run failed or is still going, or when no main run tested this ios/ tree at all.
# A red run turns green by re-running its failed jobs (Actions: Re-run failed jobs); then run the TestFlight job again.
#
# Env: GH_REPO (owner/name) and GH_TOKEN for the API; RUNS_JSON, a file of the runs API's answer, instead of the API (the tests).
set -euo pipefail

sha=${1:?usage: ios-main-green.sh SHA}
want=$(git rev-parse "$sha:ios")

if [ -n "${RUNS_JSON:-}" ]; then
  runs=$(cat "$RUNS_JSON")
else
  runs=$(gh api -X GET "repos/$GH_REPO/actions/workflows/ios.yml/runs" -f branch=main -f per_page=100)
fi

# Newest first: the first run of a matching tree is the one that counts for a red or a running result, but any green one passes.
red="" running=""
while IFS=$'\t' read -r id head event status conclusion url; do
  [ -n "$id" ] || continue
  case "$event" in push|workflow_dispatch) ;; *) continue ;; esac
  tree=$(git rev-parse -q --verify "$head:ios" 2>/dev/null || true)
  [ "$tree" = "$want" ] || continue
  if [ "$status" = completed ] && [ "$conclusion" = success ]; then
    echo "The iOS suite passed on main for this app: $url (commit ${head:0:7})"
    exit 0
  fi
  if [ "$status" != completed ]; then
    [ -n "$running" ] || running="$url"
  elif [ "$conclusion" != cancelled ] && [ "$conclusion" != skipped ]; then
    [ -n "$red" ] || red="$url ($conclusion)"
  fi
done < <(jq -r '.workflow_runs[] | [.id, .head_sha, .event, .status, (.conclusion // "none"), .html_url] | @tsv' <<<"$runs")

if [ -n "$running" ]; then
  echo "The iOS suite on main for this app has not finished: $running. Run this again once it is green." >&2
elif [ -n "$red" ]; then
  echo "The iOS suite on main for this app is red: $red. Fix it, or re-run its failed jobs if they were flaky, then run this again." >&2
else
  echo "No main iOS run tested this app (ios/ tree ${want:0:12} at ${sha:0:7}). Tag a main commit whose iOS run is green, or run ios.yml on main." >&2
fi
exit 1
