#!/usr/bin/env bash
# notes-only-reuse.sh: build.yml's `changes` job asks whether this push may reuse its parent's image instead of testing and building. It may
# when (1) the event is a push to main or release/**, (2) the diff from the first parent touches only release-notes/**, (3) the parent has a
# successful main or release/** run of build.yml (tag-validate's rule), and (4) the parent's image sha-<parent7> is on GHCR. Anything else, or
# anything it cannot read, answers reuse=false and the full build runs. Writes reuse=true|false and parent=<full sha> to $GITHUB_OUTPUT.
# Env: EVENT, REF, REPO, GH_TOKEN, ACTOR. Run from a full-history checkout of the commit.
set -u
out=${GITHUB_OUTPUT:-/dev/stdout}
no() { echo "notes-only reuse: no ($1); the full build runs."; echo "reuse=false" >> "$out"; exit 0; }
[ "${EVENT:-}" = push ] || no "not a push"
case "${REF:-}" in refs/heads/main|refs/heads/release/*) ;; *) no "not main or release/**" ;; esac
parent=$(git rev-parse -q --verify 'HEAD^1^{commit}') || no "no parent commit"
files=$(git diff --no-renames --name-only "$parent" HEAD) || no "cannot diff against the parent"
[ -n "$files" ] || no "empty diff"
echo "$files"
if echo "$files" | grep -v -E '^release-notes/' | grep -q .; then no "the diff touches more than release-notes/"; fi
count=$(gh run list --repo "$REPO" --workflow build.yml --commit "$parent" --status success --limit 20 --json headBranch,event \
  --jq '[.[] | select((.event == "push" and (.headBranch == "main" or (.headBranch | startswith("release/")))) or (.event == "workflow_dispatch" and .headBranch == "main"))] | length') || no "cannot list the parent's runs"
[ "${count:-0}" -ge 1 ] || no "parent ${parent:0:7} has no successful main or release/** build"
echo "$GH_TOKEN" | docker login ghcr.io -u "$ACTOR" --password-stdin >/dev/null 2>&1 || no "cannot log in to GHCR"
docker buildx imagetools inspect "ghcr.io/${REPO}:sha-${parent:0:7}" >/dev/null 2>&1 || no "image sha-${parent:0:7} is not on GHCR"
echo "notes-only reuse: yes. Parent ${parent:0:7} built green and its image exists."
{ echo "reuse=true"; echo "parent=$parent"; } >> "$out"
