#!/bin/bash
# Makes the App Store screenshots on this Mac: the same steps as .github/workflows/ios-store-screenshots.yml (debug build with the
# -rivolt-store-shot launch argument, the same waits and retries, framed by store_shots.py), for when the GitHub macOS runners queue.
#
#   ios/tools/capture-local.sh OUT_DIR
#
# Shoots the checkout this script is in, so check out the commit whose app code the release has (for 1.5.21: main at bb61dc3, whose
# ios/Rivolt differed from the v1.5.21 tag only in screens no shot shows). Needs Xcode with the iOS 27.2 simulator runtime, xcodegen,
# and Python 3.10 or newer for Pillow (PYTHON=/opt/homebrew/bin/python3.12 when the system python3 is older). One heavy iOS job at a time on a shared Mac: it waits for the Mac lock (ios-ci-local and the infra diff-preview check share it) and takes about 50 minutes once it has it.
#
# xcodegen regenerates ios/Rivolt.xcodeproj in this checkout (not tracked in Git), as the workflow does.
# OUT_DIR (new, or without raw/ and store/) gets raw/<size>/<name>-dark.png (the screens), store/<size>/<name>-dark.png (framed: 6.9 is 1320x2868 and is the set
# ios/store/asc_listing.py uploads with --shots-dir OUT_DIR/store; 6.3 is 1206x2622), store/pro-promo.png, and dd/ (the build).
# The two simulators it creates are deleted at the end. Sizes run one after the other: the demo server limits heavy reads per client.
set -uo pipefail
out=${1:?usage: ios/tools/capture-local.sh OUT_DIR}
# One heavy job at a time on a shared Mac: run inside the Mac-wide lock that scripts/ios-ci-local.sh and the infra diff-preview check share (the
# wrapper waits for them, holds the gate for the whole run and frees it on exit or kill). Already inside it (MAC_HEAVY_HELD names the live gate owner): run.
lock=${CI_LOCAL_LOCK:-$HOME/rivolt-worktrees/_shared/lead-backup/.ci-local.lock}
held=$(sed -n 's/.*pid \([0-9]*\).*/\1/p' "$lock/owner" 2>/dev/null)
if [ -z "${MAC_HEAVY_HELD:-}" ] || [ "$held" != "$MAC_HEAVY_HELD" ] || ! kill -0 "$held" 2>/dev/null; then
  wrapper=${MAC_HEAVY_WRAPPER:-$HOME/rivolt-worktrees/_team-tools/ops/ci-local/mac-heavy.sh}
  [ -x "$wrapper" ] || { echo "capture-local.sh needs the Mac lock wrapper ($wrapper, from rivolt-infra ops/ci-local); not found, so it will not run unlocked"; exit 2; }
  exec "$wrapper" capture-local -- "$0" "$@"
fi
mkdir -p "$out" && out=$(cd "$out" && pwd)
# A screenshot that fails would leave an older picture in place, framed as new: start only with no earlier shots in OUT_DIR.
[ -z "$(ls -A "$out/raw" "$out/store" 2>/dev/null)" ] || { echo "$out already holds raw/ or store/ shots: use a new OUT_DIR"; exit 2; }
cd "$(dirname "$0")/../.." || exit 1
py=${PYTHON:-python3}
for t in xcodebuild xcrun xcodegen "$py"; do command -v "$t" >/dev/null || { echo "missing tool: $t"; exit 2; }; done
echo "commit $(git rev-parse HEAD)$(git diff --quiet HEAD -- ios || echo ' (with uncommitted changes in ios/)')"
xcodebuild -version | head -1

# Pillow pinned by version and hash, as in the workflow.
venv="$out/venv"
[ -x "$venv/bin/python" ] || "$py" -m venv "$venv" || exit 1
"$venv/bin/pip" install --quiet --require-hashes --only-binary=:all: -r ios/tools/requirements.txt || exit 1

(cd ios && xcodegen generate -q) || exit 1
rt=com.apple.CoreSimulator.SimRuntime.iOS-27-2
u69=$(xcrun simctl create store-local-6.9 com.apple.CoreSimulator.SimDeviceType.iPhone-18-Pro-Max "$rt") || exit 1
u63=$(xcrun simctl create store-local-6.3 com.apple.CoreSimulator.SimDeviceType.iPhone-17 "$rt") || { xcrun simctl delete "$u69"; exit 1; }
trap 'xcrun simctl shutdown "$u69" "$u63" >/dev/null 2>&1; xcrun simctl delete "$u69" "$u63" >/dev/null 2>&1' EXIT
echo "simulators: 6.9 $u69, 6.3 $u63"

xcodebuild build -project ios/Rivolt.xcodeproj -scheme Rivolt -destination "id=$u69" -derivedDataPath "$out/dd" \
  CODE_SIGN_STYLE=Manual CODE_SIGN_IDENTITY=- DEVELOPMENT_TEAM= -quiet || exit 1
app="$out/dd/Build/Products/Debug-iphonesimulator/Rivolt.app"
bid=$(/usr/libexec/PlistBuddy -c 'Print CFBundleIdentifier' "$app/Info.plist") || exit 1

failed=0
shoot() {  # name, launch args...
  local name=$1; shift
  local f="$raw/$name-dark.png" attempt try sz
  xcrun simctl ui "$udid" appearance dark
  # The demo server can refuse a heavy read, and a detail screen then shows an empty list: those two are shot again, up to three times.
  for attempt in 1 2 3; do
    xcrun simctl launch --terminate-running-process "$udid" "$bid" "$@" >/dev/null || { echo "launch failed: $name"; failed=1; return; }
    case "$name" in plan) sleep 150 ;; now|drive|charge) sleep 110 ;; *) sleep 40 ;; esac  # plan: the map tiles come after the plan
    for try in 1 2 3; do
      xcrun simctl io "$udid" screenshot "$f" >/dev/null 2>&1 || true
      [ -f "$f" ] && [ "$(stat -f%z "$f")" -gt 20000 ] && break
      sleep 5
    done
    sz=$(stat -f%z "$f" 2>/dev/null || echo 0)
    echo "$size $name attempt $attempt: $sz bytes"
    case "$name" in drive|charge) [ "$sz" -gt 300000 ] && break ;; *) break ;; esac
    sleep 90
  done
  [ -f "$f" ] || failed=1
  sleep 70  # let the demo server's read allowance refill before the next launch
}

for size in 6.9 6.3; do
  if [ "$size" = 6.9 ]; then udid=$u69; else udid=$u63; fi
  raw="$out/raw/$size"; mkdir -p "$raw"
  xcrun simctl boot "$udid" >/dev/null 2>&1 || true
  xcrun simctl bootstatus "$udid" -b >/dev/null
  xcrun simctl status_bar "$udid" override --time "9:41" --batteryState charged --batteryLevel 100 --cellularMode active --cellularBars 4 --wifiBars 3
  xcrun simctl install "$udid" "$app" || exit 1
  for name in now drive charge money plan truck; do shoot "$name" -rivolt-store-shot "$name"; done
  shoot trust -rivolt-preview signin
  xcrun simctl shutdown "$udid" >/dev/null 2>&1 || true
  "$venv/bin/python" -I ios/tools/store_shots.py "$raw" "$out/store/$size" dark || failed=1
done
"$venv/bin/python" -I ios/tools/pro_promo.py "$out/store/pro-promo.png" || failed=1
ls -l "$out/store/6.9" "$out/store/6.3"
echo "Open every picture before any upload (the Plan map needs its tiles)."
exit $failed
