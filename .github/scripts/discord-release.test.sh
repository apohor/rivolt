#!/usr/bin/env bash
# Tests for discord-release.sh: payload shape, no mentions, truncation, skips, and that the URL is never printed.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); t=$(mktemp -d); fail=0
ck() { if [ "$2" = "$3" ]; then echo "ok   $1"; else echo "FAIL $1: got '$2' want '$3'"; fail=1; fi; }
printf -- '- One.\n- Two @everyone.\n' >"$t/v1.2.3.md"
out=$(NOTES_DIR=$t DRY_RUN=1 bash "$here/discord-release.sh" v1.2.3)
ck "payload is JSON with content" "$(jq -r '.content|startswith("**Rivolt v1.2.3**")' <<<"$out")" true
ck "changelog link present" "$(jq -r '.content|contains("https://rivolt.dev/changelog")' <<<"$out")" true
ck "mentions off" "$(jq -c '.allowed_mentions' <<<"$out")" '{"parse":[]}'
head -c 5000 /dev/zero | tr '\0' x >"$t/v1.2.4.md"
out=$(NOTES_DIR=$t DRY_RUN=1 bash "$here/discord-release.sh" v1.2.4)
ck "long notes fit 2000 chars" "$(jq '.content|length<=2000' <<<"$out")" true
ck "long notes keep the link" "$(jq -r '.content|contains("rivolt.dev/changelog")' <<<"$out")" true
ck "rc tag posts nothing" "$(NOTES_DIR=$t DRY_RUN=1 bash "$here/discord-release.sh" v1.2.3-rc.1)" "discord: 'v1.2.3-rc.1' is not a final release tag; nothing posted."
out=$(NOTES_DIR=$t bash "$here/discord-release.sh" v1.2.3); ck "empty secret skips quietly" "$out" "discord: no webhook configured; nothing posted."
out=$(NOTES_DIR=$t DISCORD_RELEASES_WEBHOOK='http://127.0.0.1:9/secret-path-xyz' bash "$here/discord-release.sh" v1.2.3; echo "exit=$?")
ck "failed post warns, exits 0" "$(grep -c '::warning::discord: post for v1.2.3 failed' <<<"$out")/$(grep -c 'exit=0' <<<"$out")" "1/1"
ck "URL never printed" "$(grep -c 'secret-path-xyz' <<<"$out")" 0
exit $fail
