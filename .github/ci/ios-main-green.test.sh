#!/usr/bin/env bash
# Tests for ios-main-green.sh, in a scratch repo with a canned runs API answer.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
t=$(mktemp -d)   # left for the runner to discard
fail=0
git init -q "$t/r"; cd "$t/r"
git config user.email t@example.com; git config user.name t
mkdir ios; echo 1 >ios/a; git add -A; git commit -qm one; c1=$(git rev-parse HEAD)
echo x >web.txt; git add -A; git commit -qm web; c2=$(git rev-parse HEAD)        # same ios/ tree as c1
echo 2 >ios/a; git add -A; git commit -qm two; c3=$(git rev-parse HEAD)          # new ios/ tree

run() { # id sha event status conclusion
  printf '{"id":%s,"head_sha":"%s","event":"%s","status":"%s","conclusion":%s,"html_url":"https://x/runs/%s"}' \
    "$1" "$2" "$3" "$4" "$( [ -n "$5" ] && printf '"%s"' "$5" || echo null)" "$1"
}
case_() { # name sha want-exit want-text runs...
  local name=$1 sha=$2 want=$3 text=$4; shift 4
  local IFS=,; printf '{"workflow_runs":[%s]}' "$*" >"$t/runs.json"
  out=$(RUNS_JSON="$t/runs.json" bash "$here/ios-main-green.sh" "$sha" 2>&1); code=$?
  if [ "$code" = "$want" ] && grep -q -- "$text" <<<"$out"; then echo "ok   $name"; else echo "FAIL $name: exit $code (want $want):"; echo "$out"; fail=1; fi
}
case_ "green run of the same commit passes" "$c1" 0 "runs/1" "$(run 1 "$c1" push completed success)"
case_ "green run of an earlier commit with the same ios/ tree passes" "$c2" 0 "runs/1" "$(run 1 "$c1" push completed success)"
case_ "a manual run on main counts" "$c1" 0 "runs/4" "$(run 4 "$c1" workflow_dispatch completed success)"
case_ "a run of another ios/ tree does not count" "$c3" 1 "No main iOS run" "$(run 1 "$c1" push completed success)"
case_ "a red run fails and is named" "$c3" 1 "runs/2 (failure)" "$(run 2 "$c3" push completed failure)"
case_ "a running run fails and is named" "$c3" 1 "runs/3" "$(run 3 "$c3" push in_progress "")"
case_ "a re-run that went green passes" "$c3" 0 "runs/5" "$(run 6 "$c3" push completed failure)" "$(run 5 "$c3" push completed success)"
case_ "a cancelled run alone is not a pass" "$c3" 1 "No main iOS run" "$(run 7 "$c3" push completed cancelled)"
case_ "a PR run does not count" "$c3" 1 "No main iOS run" "$(run 8 "$c3" pull_request completed success)"
exit $fail
