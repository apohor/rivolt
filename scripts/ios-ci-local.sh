#!/usr/bin/env bash
# Run a PR's iOS checks (.github/workflows/ios.yml) on this Mac and post a commit status per check, for when the macOS runner queue is slow.
#
#   scripts/ios-ci-local.sh <PR number> [--only "build-test,ui-tests (rest)"] [--no-status] [--keep]
#
# Checks: every macOS job of ios.yml as GitHub names it (build-test, unit-tests-ios-26-compat, ui-tests (plan), (plan-small), (rest), ...),
# run from the workflow file of the exact PR head, so the steps cannot drift: the same xcodegen/xcodebuild commands, the same test
# selection, the same step time limits. The head itself is tested (a clean worktree at that sha), not a merge with main.
# Statuses: "local/<check>" on the head sha. Before the first check runs, every check this run will run (all, or the --only list) gets
# state=pending ("queued locally on head <sha7>"), so a watcher sees the checks still to come and not just the ones that finished.
# Each check then ends in success or failure, with the sha7, test counts, time and tool versions. A check that cannot run here (a
# simulator runtime this Mac lacks, or a workflow feature the runner does not reproduce) ends in error ("cannot run on this Mac") and is
# listed as CANNOT RUN, so it never counts as passed. A run that is interrupted (INT/TERM/exit) turns every still-pending check into
# error "interrupted".
#
# Simulator: each check runs on a new device of the type and runtime the workflow's sim step picks, created for the check and deleted after it
# (never booted, cold like a fresh GitHub runner's; scripts/ios_ci_local_run.py). Warm local devices hid a hang that showed only on GitHub (#2831).
# What differs from CI: this Mac's Xcode and simulators instead of the runner image (the run prints the versions); xcodegen is
# this Mac's (the pinned download is skipped); a check whose simulator runtime is not installed here does not run. When a pinned Xcode is not
# installed (unit-tests-ios-26-compat pins 26.3) the Mac's Xcode is used and the status says "CI uses Xcode 26.3". The job's `tools` (ubuntu) and the label-gated screenshots/appstore jobs are not run.
#
# One heavy run at a time: the same lock as ops/ci-local (rivolt-infra). An iOS run takes the lock for its whole run and waits for the infra diff-preview slots in use to end; an infra diff-preview waits while this runs.
# Credentials: the gh token is used only for the status calls; steps run with every token/secret-looking variable removed.
# Cancelling the queued GitHub run stays a manual step. Work happens in a worktree under ~/rivolt-worktrees (removed on exit unless --keep).
set -uo pipefail

REPO_SLUG="apohor/rivolt"
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MAIN_REPO="$(git -C "$SELF_DIR" rev-parse --show-toplevel)"
LOCK=${CI_LOCAL_LOCK:-$HOME/rivolt-worktrees/_shared/lead-backup/.ci-local.lock}

pr="" ; post_status=1 ; keep=0 ; only=""
while [ $# -gt 0 ]; do
  case "$1" in
    --no-status) post_status=0 ;;
    --keep) keep=1 ;;
    --only) only="${2:?--only needs a comma list}"; shift ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    -*) echo "unknown flag $1" >&2; exit 2 ;;
    *) [ -z "$pr" ] || { echo "one PR only" >&2; exit 2; }; pr="$1" ;;
  esac
  shift
done
[[ "$pr" =~ ^[0-9]{1,6}$ ]] || { echo "usage: scripts/ios-ci-local.sh <PR number> [--only a,b] [--no-status] [--keep]" >&2; exit 2; }
# A fork PR runs its own steps, project and build phases as this user: refuse unless GitHub says the head is in this repo (fail closed).
[ "$(gh pr view "$pr" -R "$REPO_SLUG" --json isCrossRepository -q .isCrossRepository 2>/dev/null)" = "false" ] || { echo "refusing PR #$pr: not confirmed as a same-repo PR (fork PRs and API errors are refused)" >&2; exit 2; }
for t in git gh yq python3 xcodegen xcodebuild; do command -v "$t" >/dev/null 2>&1 || { echo "missing tool: $t" >&2; exit 2; }; done

head_sha="$(gh pr view "$pr" -R "$REPO_SLUG" --json headRefOid -q .headRefOid)" || exit 2
sha7="${head_sha:0:7}"
git -C "$MAIN_REPO" fetch -q origin "+refs/pull/$pr/head:refs/ci-local/pr-$pr-head" || exit 2
[ "$(git -C "$MAIN_REPO" rev-parse "refs/ci-local/pr-$pr-head")" = "$head_sha" ] || { echo "PR head moved while fetching; run again" >&2; exit 2; }

# --- the lock: one heavy run at a time, shared with ops/ci-local (a diff-preview run too) ---------------------------------------
me="${CLAUDE_TEAMMATE:-${USER:-?}} pid $$ args ios-ci-local $pr"
deadline=$(( $(date +%s) + 7200 ))
mkdir -p "$(dirname "$LOCK")"
until mkdir "$LOCK" 2>/dev/null; do
  opid=$(sed -n 's/.*pid \([0-9]*\).*/\1/p' "$LOCK/owner" 2>/dev/null)
  if [ -n "$opid" ] && ! kill -0 "$opid" 2>/dev/null; then echo "lock: owner pid $opid is gone, taking over"; rm -f "$LOCK/owner"; rmdir "$LOCK" 2>/dev/null; continue; fi
  [ "$(date +%s)" -ge "$deadline" ] && { echo "lock: gave up after 2 h; held by: $(cat "$LOCK/owner" 2>/dev/null)"; exit 75; }
  echo "lock: waiting for: $(cat "$LOCK/owner" 2>/dev/null)"; sleep 30
done
echo "$me since $(date -u +%H:%M:%SZ)" > "$LOCK/owner"
work="$HOME/rivolt-worktrees/ios-ci-local-$pr-$sha7"
declare -a pending=()
temp_root=""
cleanup() {
  trap '' INT TERM   # a second signal must not cut the status posts, the worktree removal or the lock release short
  for c in "${pending[@]+"${pending[@]}"}"; do post "$c" error "interrupted before this check finished (head $sha7)"; done
  pending=()
  [ -z "$temp_root" ] || rm -rf "$temp_root"
  if [ "$keep" != 1 ]; then git -C "$MAIN_REPO" worktree remove --force "$work" >/dev/null 2>&1; git -C "$MAIN_REPO" worktree prune --expire now >/dev/null 2>&1; fi
  rm -f "$LOCK/owner"; rmdir "$LOCK" 2>/dev/null
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# Holding $LOCK stops new infra diff-preview runs from taking a slot (they take the lock only to claim one); wait here for the slots in use
# ($LOCK.slots/<k>/owner, "<who> pid N ...") and for any diff-preview kind cluster (argocd-diff-preview or argocd-diff-preview-<pr>-<pid>) to end.
diff_busy() {
  local o p
  for o in "$LOCK".slots/*/owner; do
    [ -f "$o" ] || continue
    p=$(sed -n 's/.*pid \([0-9]*\).*/\1/p' "$o" 2>/dev/null)
    if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then return 0; fi
  done
  # a per-run cluster counts only while its run (the pid in its name) is alive; the infra script sweeps orphans on its next run
  local n
  for n in $(docker ps --format '{{.Label "io.x-k8s.kind.cluster"}}' 2>/dev/null | sort -u); do
    case "$n" in
      argocd-diff-preview) return 0 ;;
      argocd-diff-preview-*-[0-9]*) kill -0 "${n##*-}" 2>/dev/null && return 0 ;;
    esac
  done
  # the infra kind loop (ops/kind-loop/up.sh) keeps its own colima profile rivolt-kind* running between cases
  n=$(colima list 2>/dev/null | awk '$1 ~ /^rivolt-kind/ && $2 == "Running" {print $1; exit}')
  [ -z "$n" ] || return 0
  return 1
}
while diff_busy && [ "$(date +%s)" -lt "$deadline" ]; do
  echo "lock: a diff-preview run or the kind loop is still using the Mac; waiting"; sleep 30
done

# --- a clean worktree at the exact head -----------------------------------------------------------------------------------------
git -C "$MAIN_REPO" worktree remove --force "$work" >/dev/null 2>&1 || true
rm -rf "$work"; git -C "$MAIN_REPO" worktree prune --expire now
git -C "$MAIN_REPO" worktree add -q --detach "$work" "$head_sha" || exit 2
[ "$(git -C "$work" rev-parse HEAD)" = "$head_sha" ] || { echo "worktree is not at the head" >&2; exit 2; }
echo "== PR #$pr head $sha7 in $work"

temp_root="$(mktemp -d "$HOME/rivolt-worktrees/ios-ci-local-tmp.XXXXXX")"
wf_json="$temp_root/ios.json"
yq -o=json '.' "$work/.github/workflows/ios.yml" > "$wf_json" || exit 2
runner="$SELF_DIR/ios_ci_local_run.py"   # the runner of the checkout this script runs from, never the one in the PR under test

post() { # <check> <state> <description>
  [ "$post_status" = 1 ] || return 0
  gh api "repos/$REPO_SLUG/statuses/$head_sha" -f state="$2" -f context="local/$1" -f description="${3:0:140}" >/dev/null 2>&1 \
    || echo "warning: could not post status local/$1" >&2
}

declare -a summary; overall=0
declare -a todo=() all=()
while IFS= read -r check; do [ -n "$check" ] && all+=("$check"); done < <(python3 -I "$runner" list "$wf_json")
if [ -n "$only" ]; then
  # --only names must be exact check names (spaces around the commas are trimmed); an unknown one stops the run before anything is posted,
  # or a check the caller meant would be silently left out of the pending set and the summary.
  declare -a want=(); IFS=',' read -r -a want <<< "$only"
  for check in "${want[@]+"${want[@]}"}"; do
    check="${check#"${check%%[![:space:]]*}"}"; check="${check%"${check##*[![:space:]]}"}"
    hit=0; for c in "${all[@]+"${all[@]}"}"; do [ "$c" = "$check" ] && hit=1; done
    [ $hit = 1 ] || { echo "unknown check in --only: '$check'; the checks are: $(printf '%s; ' "${all[@]+"${all[@]}"}")" >&2; exit 2; }
    todo+=("$check")
  done
else
  todo=("${all[@]+"${all[@]}"}")
fi
# Every check of this run is announced as pending before the first one starts (see the header).
for check in "${todo[@]+"${todo[@]}"}"; do pending+=("$check"); post "$check" pending "queued locally on head $sha7"; done
resolve() { # <check>: drop it from the pending list once its final status is posted
  local c; local -a rest=()
  for c in "${pending[@]+"${pending[@]}"}"; do [ "$c" = "$1" ] || rest+=("$c"); done
  pending=("${rest[@]+"${rest[@]}"}")
}
for check in "${todo[@]+"${todo[@]}"}"; do
  echo; echo "=== $check"
  tdir="$temp_root/$(printf '%s' "$check" | tr -c 'A-Za-z0-9' '_')"; res="$tdir.result.json"
  python3 -I "$runner" run "$wf_json" "$check" --checkout "$work" --temp "$tdir" --result "$res"; rc=$?
  case $rc in
    0|1)
      state=success; [ $rc = 1 ] && state=failure
      desc="$(python3 -I - "$res" "$sha7" "$state" <<'PY'
import json, sys
r = json.load(open(sys.argv[1])); sha7, state = sys.argv[2], sys.argv[3]
t = r.get("totalTestCount")
counts = f"{r.get('passedTests')} passed, {r.get('failedTests')} failed, {r.get('skippedTests')} skipped of {t}" if t is not None else ("tests did not report" if state == "success" else f"failed in '{r.get('failed_step')}'")
print(f"{'passed' if state == 'success' else 'FAILED'} locally on head {sha7}: {counts}; {r['seconds'] // 60} min; {r['xcode']}, xcodegen {r['xcodegen']}")
PY
)"
      post "$check" "$state" "$desc"; resolve "$check"
      if [ $rc = 0 ]; then summary+=("PASS        $check  ($desc)"); else summary+=("FAIL        $check  ($desc)"); overall=1; fi ;;
    *) post "$check" error "cannot run on this Mac (head $sha7)"; resolve "$check"
       summary+=("CANNOT RUN  $check  (status error; see the line above)"); overall=1 ;;
  esac
done

echo; echo "=== summary for PR #$pr $sha7"
printf '%s\n' "${summary[@]+"${summary[@]}"}"
exit $overall
