#!/usr/bin/env bash
# Render every .drawio file under img/ to a PNG next to it (<name>.drawio.png).
#
# The PNG embeds the diagram source, so it can be opened and edited in draw.io
# directly. Needs draw.io Desktop (https://github.com/jgraph/drawio-desktop);
# on headless Linux run it under xvfb-run.
#
#   scripts/render-diagrams.sh                # all of img/
#   scripts/render-diagrams.sh path/to/dir    # one directory
#   DRAWIO=/path/to/drawio SCALE=3 scripts/render-diagrams.sh
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
target="${1:-$root/img}"
scale="${SCALE:-2}"

find_drawio() {
  if [[ -n "${DRAWIO:-}" ]]; then echo "$DRAWIO"; return; fi
  for c in drawio draw.io; do
    if command -v "$c" >/dev/null 2>&1; then command -v "$c"; return; fi
  done
  for c in "/Applications/draw.io.app/Contents/MacOS/draw.io" /opt/drawio/drawio /usr/bin/drawio; do
    if [[ -x "$c" ]]; then echo "$c"; return; fi
  done
  echo "render-diagrams: draw.io desktop not found; set DRAWIO=/path/to/drawio" >&2
  exit 1
}
drawio="$(find_drawio)"

status=0
while IFS= read -r -d '' f; do
  out="$f.png"
  # draw.io logs harmless sandbox noise on macOS; only surface real failures.
  if "$drawio" --export --format png --scale "$scale" --embed-diagram --theme light \
       --output "$out" "$f" >/dev/null 2>&1 && [[ -s "$out" ]]; then
    echo "${f#"$root"/} -> ${out#"$root"/}"
  else
    echo "render-diagrams: failed to render $f" >&2
    status=1
  fi
done < <(find "$target" -name '*.drawio' -print0 | sort -z)
exit $status
