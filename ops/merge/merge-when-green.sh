#!/bin/zsh
# merge-when-green.sh PR SHA7: wait for go/integration/web to pass on PR at SHA7, then merge at that SHA (auto-merge has stalled on CLEAN PRs before).
set -u
N=$1; W=$2
# Moved into Git from _shared/lead-backup (owner Nov 22: merge automation runs only from Git). The ledger files (holds.txt, owner-waivers.txt,
# da-approvals.txt) stay outside the repo: RIVOLT_LEAD_BACKUP names their directory.
LB=${RIVOLT_LEAD_BACKUP:-$HOME/rivolt-worktrees/_shared/lead-backup}
# Holds (lead, Nov 13): a "#N reason" line in holds.txt stops the merge, whatever the messages say. Messages can arrive late; this file can't.
H="$LB/holds.txt"; h=$(grep -E "^#$N( |$)" "$H" 2>/dev/null | head -1)
[ -n "$h" ] && { echo "#$N is on HOLD ($h); not merging. Lead removes the line to release it."; exit 6; }
# Freeze (lead, Nov 22): a "FREEZE reason; allow: #N #M" line in holds.txt stops every merge to main except the PRs after "allow:".
# Used while a release candidate is being cut or fixed, so rc.N+1 differs from the qa-checked rc.N only by the named fix.
# No "allow:" token means nothing is allowed (a "#N" inside the reason does not count; reviewer, Nov 22).
fz=$(grep -E "^FREEZE( |$)" "$H" 2>/dev/null | head -1)
if [ -n "$fz" ]; then
  al=""; case "$fz" in *allow:*) al="${fz##*allow:}";; esac
  echo "$al" | grep -qE "(^| )#$N( |$)" || { echo "main is FROZEN ($fz); #$N is not on its allow list; not merging."; exit 6; }
fi
# Owner-gated changes (lead, Nov 22, after #2477 merged from a reviewer's label; widened and hardened on the reviewer's read):
# a PR that changes the live Terms, Privacy or support page, the Terms version, the free window, entitlements or the price table,
# or that says in its title or by the label owner-gated that it needs the owner, merges only with a line
#   "#N <sha7> OWNER-OK <his words or the delegation>"   in owner-waivers.txt, for the head being merged (a new wording needs a new line).
# A reviewer's approval is never the owner's. Tests and archived Terms copies do not trigger it. It fails CLOSED: if GitHub does not
# answer, nothing merges. The file list is read page by page (a PR can touch more than 100 files).
OW="$LB/owner-waivers.txt"
ti=$(gh pr view $N -R apohor/rivolt --json title,labels --jq '.title + "|" + ([.labels[].name]|join(","))' 2>/dev/null)
fl=$(gh api --paginate "repos/apohor/rivolt/pulls/$N/files" --jq '.[].filename' 2>/dev/null); frc=$?
[ -n "$ti" ] && [ $frc -eq 0 ] && [ -n "$fl" ] || { echo "#$N: could not read its title or file list from GitHub; not merging (the owner guard fails closed). Retry."; exit 8; }
og=$(echo "$fl" | grep -E '^(web/src/content/(terms|privacy|support)\.md|internal/api/terms\.go|internal/histwin/[^/]+\.go|internal/entitlements/.+\.go|cmd/rivolt/pricing\.go)$' | grep -v '_test\.go$' | tr '\n' ' ')
if [ -n "$og" ] || echo "${ti%%|*}" | grep -qiE "needs (the )?owner|owner[- ](gate|gated|ok|decision|approv)|waiting on (the )?owner" || echo ",${ti##*|}," | grep -q ",owner-gated,"; then
  grep -qE "^#$N ${W}[0-9a-f]* +OWNER-OK( |$)" "$OW" 2>/dev/null || { echo "#$N is owner-gated (files: ${og:-none}; title: ${ti%%|*}); no \"#$N $W OWNER-OK ...\" line in owner-waivers.txt for this head; not merging."; exit 8; }
fi
# DA's approval must be recorded for this exact SHA (lead appends "#N SHA7" to da-approvals.txt on DA's message).
# Merging #924 before DA's word showed the script checks CI, not approval. Refusal lines also start with "#N sha" (DA, Nov 13):
# only verdict lines count (the word right after the SHA), and the LATEST verdict for the SHA decides; notes are ignored.
# Verdict rule (Nov 13): the last line that is either any verdict on this SHA or a yes on any SHA of the PR must be a yes on this SHA. A later yes on another head supersedes this one; a WITHDRAWN on an old head does not block the new one.
grep -E "^#${N} (${W}[0-9a-f]* +(APPROVED|RE-ACK|CI GREEN|NOT APPROVED|STILL NOT APPROVED|CHANGES REQUESTED|WITHDRAWN|HELD)|[0-9a-f]{7,} +(APPROVED|RE-ACK|CI GREEN))" "$LB/da-approvals.txt" 2>/dev/null | tail -1 | grep -qE "^#${N} ${W}[0-9a-f]* +(APPROVED|RE-ACK|CI GREEN)" || { echo "#$N $W: no DA approval recorded in da-approvals.txt; not merging"; exit 5; }
cd /Users/anton/repos/rivolt/rivolt || exit 1
for i in $(seq 1 60); do
  st=$(gh pr view $N --json state --jq .state); [ "$st" = MERGED ] && { echo "#$N already merged"; exit 0; }
  F=$(gh pr view $N --json headRefOid --jq .headRefOid)
  # An API timeout returns an empty head; retry rather than treat it as "moved".
  [ -z "$F" ] && { sleep 30; continue; }
  case $F in $W*) ;; *) echo "#$N head moved to ${F:0:7}; not merging"; exit 1;; esac
  # Required checks, newest run only per name. A "fail" that comes from a cancelled run (a superseded duplicate)
  # counts as pending, since the live run's row for that check may not exist yet.
  C=""
  for row in ${(f)"$(gh pr checks $N 2>/dev/null | awk -F'\t' '$1=="go"||$1=="integration"||$1=="web"||$1=="e2e-ok"{ if (match($4,/runs\/[0-9]+/)) { r=substr($4,RSTART+5,RLENGTH-5)+0 } else r=0; if (!($1 in best) || r>best[$1]) { best[$1]=r; st[$1]=$2 } } END { for (k in st) print st[k]" "best[k] }')"}; do
    stt=${row%% *}; rid=${row##* }
    [ "$stt" = fail ] && [ "$(gh run view $rid --json conclusion --jq .conclusion 2>/dev/null)" = cancelled ] && stt=pending
    C="$C$stt"$'\n'
  done
  C=$(print -n "$C" | sort -u | tr '\n' ' ')
  case "$C" in *fail*) echo "#$N checks failed: $C"; exit 1;; esac
  # Any other failed check (chart, lint, ...) also blocks: #930 merged with "chart" red.
  # Rows named with an unexpanded ${{ matrix }} come from duplicate runs that died at setup; ignore them.
  # A cancelled duplicate run reports its jobs as "fail" too; count only failures from runs that weren't cancelled.
  X=""
  for row in ${(f)"$(gh pr checks $N 2>/dev/null | awk -F'\t' '$2=="fail" && $1 !~ /\$\{\{/{print $1"\t"$4}')"}; do
    name=${row%%$'\t'*}; url=${row#*$'\t'}; rid=$(echo $url | sed -n 's#.*/runs/\([0-9]*\)/.*#\1#p')
    # A job cancelled inside a run that is still queued/in progress (concurrency, Actions degraded) is not a verdict yet.
    [ -n "$rid" ] && case "$(gh run view $rid --json status,conclusion --jq '.status+"/"+.conclusion' 2>/dev/null)" in */cancelled|queued/*|in_progress/*|waiting/*|pending/*) continue;; esac
    X="$X$name "
  done
  [ -n "$X" ] && { echo "#$N other checks failed: $X"; exit 1; }
  # No required checks at all means no CI run exists for this head (retargets and
  # base-branch deletes start none). Kick one once; give up loudly instead of waiting forever.
  if [ -z "$C" ]; then
    E=$((${E:-0}+1))
    [ $E = 3 ] && { gh pr close $N >/dev/null && gh pr reopen $N >/dev/null; echo "$(date -u +%H:%M) #$N had no checks: reopened to start CI"; }
    [ $E = 9 ] && { echo "$(date -u +%H:%M) #$N still has no CI after a reopen; stopping"; exit 3; }
  fi
  echo "$(date -u +%H:%M) #$N ${F:0:7} checks: ${C:-none}"
  [ "$(gh pr view $N --json mergeable --jq .mergeable)" = CONFLICTING ] && { echo "#$N conflicts with main; needs a rebase"; exit 2; }
  # Wait while any check is still pending, so a slow non-required job can't fail after the merge.
  PEND=$(gh pr checks $N 2>/dev/null | awk -F'\t' '$2=="pending"{print $1}' | grep -v -E '^(screenshots|appstore)$' | head -1)
  [ -n "$PEND" ] && { sleep 20; continue; }
  # A "Closes/Fixes #N" in the body or any commit auto-closes an issue on merge (#930 closed #906).
  if [ -z "${ALLOW_CLOSE:-}" ]; then
    K=$( { gh pr view $N --json body --jq .body; gh pr view $N --json commits --jq '.commits[]|.messageHeadline+"\n"+.messageBody'; } | grep -i -o -E '(close[sd]?|fix(e[sd])?|resolve[sd]?) #[0-9]+' | sort -u | tr '\n' ' ')
    [ -n "$K" ] && { echo "#$N would auto-close: $K(set ALLOW_CLOSE=1 if intended)"; exit 4; }
  fi
  if [ "$C" = "pass " ] || [ "$C" = "pass skipping " ] || [ "$C" = "skipping pass " ] || [ "$C" = "skipping " ]; then
    # Migration number race (DA, Nov 13): main protection is strict=false, so two PRs can pass CI with the same next number.
    # Re-run migration-number.sh against main as it is now, right before merging, for any PR that adds a migration.
    git fetch -q origin main "+refs/pull/$N/head:refs/remotes/pr/$N" || { echo "#$N fetch failed; retrying"; sleep 15; continue; }
    git cat-file -e "$F^{commit}" 2>/dev/null || { echo "#$N head $F not fetched; retrying"; sleep 15; continue; }
    if ! git diff --quiet --no-renames --diff-filter=A origin/main "$F" -- internal/db/migrations; then
      MS=$(mktemp); git show origin/main:.github/scripts/migration-number.sh > $MS 2>/dev/null || : > $MS
      if [ -s $MS ]; then bash $MS origin/main "$F" || { rm -f $MS; echo "#$N migration number clashes with main now; renumber"; exit 7; }; fi
      rm -f $MS
    fi
    gh pr merge $N --merge --match-head-commit $F 2>&1 | tail -1
    st=$(gh pr view $N --json state --jq .state); echo "#$N $st"
    [ "$st" = MERGED ] && exit 0
    sleep 15; continue   # e.g. "Base branch was modified": retry
  fi
  sleep 20
done
echo "#$N timed out"; exit 1
