#!/usr/bin/env bash
# Tests for notes-only-reuse.sh with a throwaway repo and stub gh/docker: only a notes-only diff, with a green parent run and the parent's
# image present, reuses; every other shape (code plus notes, a rename out of release-notes, a red or missing parent, no image, a PR, a tag,
# a dispatch) answers false.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
t=$(mktemp -d); fail=0
mkdir "$t/bin"
cat >"$t/bin/gh" <<'S'
#!/usr/bin/env bash
[ "${STUB_GH:-ok}" = fail ] && exit 1
if [ "${STUB_GH:-ok}" = none ]; then echo 0; else echo 1; fi
S
cat >"$t/bin/docker" <<'S'
#!/usr/bin/env bash
case "$1" in login) [ "${STUB_LOGIN:-ok}" = ok ]; exit $? ;; esac
[ "${STUB_IMAGE:-ok}" = ok ]
S
chmod +x "$t/bin/gh" "$t/bin/docker"
r="$t/repo"; mkdir "$r"; cd "$r"; git init -q -b main
git config user.email t@t; git config user.name t; git config commit.gpgsign false
mkdir release-notes internal; echo a >release-notes/v1.md; echo code >internal/a.go; git add -A; git commit -qm base
commit_case() { # prepare HEAD by running $1
  eval "$1"; git add -A; git commit -qm c
}
run() { # name want [env...]
  local name=$1 want=$2; shift 2
  : >"$t/out"
  env "$@" GITHUB_OUTPUT="$t/out" GH_TOKEN=x REPO=o/r ACTOR=a PATH="$t/bin:$PATH" bash "$here/notes-only-reuse.sh" >"$t/log" 2>&1
  got=$(grep -E '^reuse=' "$t/out" | tail -1)
  if [ "$got" = "reuse=$want" ]; then echo "ok   $name"; else echo "FAIL $name: got '$got', want reuse=$want"; cat "$t/log"; fail=1; fi
}
P="EVENT=push REF=refs/heads/main"
commit_case 'echo b >>release-notes/v1.md; echo n >release-notes/v2.md'
run "notes-only push to main" true $P
run "notes-only push to release/**" true EVENT=push REF=refs/heads/release/x
parent=$(git rev-parse HEAD^); grep -q "parent=$parent" "$t/out" || { echo "FAIL parent output"; fail=1; }
run "a pull request never reuses" false EVENT=pull_request REF=refs/pull/1/merge
run "a manual run never reuses" false EVENT=workflow_dispatch REF=refs/heads/main
run "a tag never reuses" false EVENT=push REF=refs/tags/v1.0.0
run "another branch never reuses" false EVENT=push REF=refs/heads/feature
run "parent without a green run" false $P STUB_GH=none
run "run list unreadable" false $P STUB_GH=fail
run "parent image missing" false $P STUB_IMAGE=no
run "GHCR login fails" false $P STUB_LOGIN=no
commit_case 'echo c >>release-notes/v1.md; echo more >>internal/a.go'
run "release notes plus one code file" false $P
commit_case 'echo d >>release-notes/v1.md; mkdir -p docs; echo x >docs/x.md'
run "release notes plus a docs file" false $P
commit_case 'git mv release-notes/v2.md internal/v2.md'
run "a rename out of release-notes" false $P
commit_case 'git mv internal/v2.md release-notes/v3.md'
run "a move into release-notes also deletes a file outside it" false $P
commit_case 'echo e >>release-notes/v1.md'
run "notes-only after those" true $P
git commit -q --allow-empty -m empty
run "an empty commit" false $P
exit $fail
