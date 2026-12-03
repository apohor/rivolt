#!/usr/bin/env bash
# The release workflow's cloud-pin wiring (the decision and the edits are tested in rivolt-infra, ops/release/cloud_pin_test.py): the pin step runs before
# the promote commit so its staged edits ride it, a template change goes to a PR step on its own branch, a failure never blocks the promote, and the public
# workflow names no private path beyond the one script.
set -uo pipefail
f="$(cd "$(dirname "${BASH_SOURCE[0]}")/../workflows" && pwd)/build.yml"
fail=0
ok() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
line() { grep -n -m1 -- "$1" "$f" | cut -d: -f1; }
pin=$(line 'cloud_pin.py decide'); write=$(line 'cloud_pin.py write'); commit=$(line 'git commit -m "rivolt: promote'); pr=$(line 'Open the cloud pin PR')
ok "the decision runs before the promote commit" '[ -n "$pin" ] && [ -n "$commit" ] && [ "$pin" -lt "$commit" ]'
ok "a move stages its files before the promote commit" '[ -n "$write" ] && [ "$write" -lt "$commit" ]'
ok "the PR step comes after the promote push" '[ -n "$pr" ] && [ "$pr" -gt "$commit" ]'
ok "the decision step cannot block the promote" 'sed -n "$((pin-8)),$((pin))p" "$f" | grep -q "continue-on-error: true"'
ok "the PR step cannot block the promote" 'sed -n "$((pr)),$((pr+3))p" "$f" | grep -q "continue-on-error: true"'
ok "the PR names the changed template files" 'grep -q "Changed template files" "$f"'
ok "the PR title reads cloud: rivolt chart pin vA -> vB" 'grep -q "cloud: rivolt chart pin \${old} -> \${VERSION}" "$f"'
ok "no private cloud path is written into this workflow" '! grep -q "apps/sites/cloud" "$f"'
exit $fail
