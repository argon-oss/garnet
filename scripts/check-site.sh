#!/bin/sh
# Enforce the shared argon-cdn v3 design bundle invariant on every published page.
set -eu

# Always resolve the site relative to the repository root, not the caller's cwd.
cd "$(dirname "$0")/.."

STYLESHEET='https://cdn.jsdelivr.net/gh/argon-oss/argon-cdn@v3/design/argon.css'
FAVICON_ICO='https://cdn.jsdelivr.net/gh/argon-oss/argon-cdn@v3/favicon/favicon.ico'
FAVICON_32='https://cdn.jsdelivr.net/gh/argon-oss/argon-cdn@v3/favicon/favicon-32.png'
FAVICON_16='https://cdn.jsdelivr.net/gh/argon-oss/argon-cdn@v3/favicon/favicon-16.png'
APPLE_TOUCH='https://cdn.jsdelivr.net/gh/argon-oss/argon-cdn@v3/favicon/apple-touch-icon.png'
PINNED_LINK="<link rel=\"stylesheet\" href=\"$STYLESHEET\">"

if [ -d site ]; then
  SITE_DIR=site
else
  SITE_DIR=.
fi

violations=0
pages=0

report() {
  printf 'violation: %s\n' "$1" >&2
  violations=$((violations + 1))
}

css_files=$(find "$SITE_DIR" -type f -name '*.css' | sort)
if [ -n "$css_files" ]; then
  report "local CSS file(s) in $SITE_DIR:"
  printf '%s\n' "$css_files" >&2
fi

html_files=$(find "$SITE_DIR" -type f -name '*.html' | sort)
while IFS= read -r page; do
  [ -n "$page" ] || continue
  pages=$((pages + 1))

  stylesheet_links=$(grep -c '<link rel="stylesheet"' "$page" || true)
  pinned_links=$(grep -Fc "$PINNED_LINK" "$page" || true)
  if [ "$stylesheet_links" -ne 1 ] || [ "$pinned_links" -ne 1 ]; then
    report "$page: expected exactly one stylesheet link ($PINNED_LINK), found $stylesheet_links total and $pinned_links pinned"
  fi

  local_css=$(grep -nE '<link[^>]*href="(\./|\.\./|/)[^"]*\.css' "$page" || true)
  if [ -n "$local_css" ]; then
    report "$page: local stylesheet href:"
    printf '%s\n' "$local_css" >&2
  fi

  for link in \
    "<link rel=\"icon\" href=\"$FAVICON_ICO\" sizes=\"any\">" \
    "<link rel=\"icon\" type=\"image/png\" sizes=\"32x32\" href=\"$FAVICON_32\">" \
    "<link rel=\"icon\" type=\"image/png\" sizes=\"16x16\" href=\"$FAVICON_16\">" \
    "<link rel=\"apple-touch-icon\" href=\"$APPLE_TOUCH\">"
  do
    grep -Fq "$link" "$page" || report "$page: missing favicon link: $link"
  done
done <<EOF
$html_files
EOF

if [ "$pages" -eq 0 ]; then
  report "no HTML pages found in $SITE_DIR"
fi

if [ "$violations" -ne 0 ]; then
  printf 'site guard failed: %s violation(s)\n' "$violations" >&2
  exit 1
fi

printf 'site guard passed: %s pages\n' "$pages"
