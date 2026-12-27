#!/bin/sh
# Renders SVG charts to PNG with headless Chrome when available.
# Usage: render-charts.sh <charts-dir>
set -u
DIR=${1:-../results/charts}
CHROME=${CHROME_BIN:-}
if [ -z "$CHROME" ]; then
  for candidate in \
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
    "/Applications/Chromium.app/Contents/MacOS/Chromium" \
    "/usr/bin/google-chrome" "/usr/bin/chromium" "/usr/bin/chromium-browser"; do
    if [ -x "$candidate" ]; then CHROME="$candidate"; break; fi
  done
fi
if [ -z "$CHROME" ]; then
  echo "render-charts: Chrome/Chromium not found; SVG charts are still available" >&2
  exit 0
fi
ABS_DIR=$(cd "$DIR" && pwd)
render() {
  name=$1; width=$2; height=$3
  "$CHROME" --headless=new --disable-gpu --hide-scrollbars --force-device-scale-factor=1 \
    --window-size="$width","$height" \
    --screenshot="$ABS_DIR/$name.png" "file://$ABS_DIR/$name.svg" >/dev/null 2>&1 || true
}
render tasks_by_status 900 430
render pool_tasks 1280 500
render decision_candidates 1280 1392
render score_breakdown 1240 520
render metrics_dashboard 1240 560
