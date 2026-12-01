#!/usr/bin/env bash
# discord-release.sh TAG: post a final release's short notes (release-notes/TAG.md) and the changelog link to the Discord #releases webhook.
# The webhook URL comes only from $DISCORD_RELEASES_WEBHOOK and is never printed. Empty = skip quietly. DRY_RUN=1 prints the JSON payload and
# posts nothing. A failed post is a warning, never a failure: the release is already published. Mentions are switched off (allowed_mentions).
set -uo pipefail
tag=${1:-}
[[ $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || { echo "discord: '$tag' is not a final release tag; nothing posted."; exit 0; }
notes="${NOTES_DIR:-release-notes}/$tag.md"
[ -s "$notes" ] || { echo "::warning::discord: $notes is missing or empty; nothing posted."; exit 0; }
body=$(tr -d '\r' <"$notes")
footer=$'\n\nFull changelog: https://rivolt.dev/changelog\nRivolt is unofficial and not affiliated with Rivian.'
head="**Rivolt $tag**"$'\n\n'
max=$((2000 - ${#head} - ${#footer} - 4))
[ ${#body} -le $max ] && cut=$body || cut="${body:0:$max}..."
payload=$(jq -n --arg c "$head$cut$footer" '{content:$c, allowed_mentions:{parse:[]}}') || { echo "::warning::discord: could not build the payload."; exit 0; }
if [ "${DRY_RUN:-}" = 1 ]; then echo "$payload"; exit 0; fi
[ -n "${DISCORD_RELEASES_WEBHOOK:-}" ] || { echo "discord: no webhook configured; nothing posted."; exit 0; }
# The URL goes to curl on stdin (not argv) and curl's own messages are dropped, so it cannot reach the log.
code=$(printf 'url = "%s"\n' "$DISCORD_RELEASES_WEBHOOK" | curl -K - -sS --max-time 20 -o /dev/null -w '%{http_code}' \
  -H 'Content-Type: application/json' -d "$payload" 2>/dev/null) || code=000
case $code in 2??) echo "discord: posted $tag.";; *) echo "::warning::discord: post for $tag failed (HTTP $code); the release is unaffected.";; esac
exit 0
