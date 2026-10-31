#!/bin/sh
# Install the latest claude-cleaner release (macOS).
#   curl -fsSL https://raw.githubusercontent.com/KieranHolroyd/claude-cleaner/main/install.sh | sh
# Options: BIN_DIR=/some/dir  VERSION=v0.1.0
set -eu
REPO="KieranHolroyd/claude-cleaner"
[ "$(uname -s)" = "Darwin" ] || { echo "claude-cleaner is macOS-only" >&2; exit 1; }
VERSION="${VERSION:-$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest" | sed 's#.*/tag/##')}"
case "$VERSION" in v*) ;; *) echo "could not determine latest version" >&2; exit 1 ;; esac
ASSET="claude-cleaner_${VERSION}_darwin_universal.tar.gz"
BASE="https://github.com/$REPO/releases/download/$VERSION"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
echo "Downloading claude-cleaner $VERSION..."
curl -fsSL -o "$TMP/$ASSET" "$BASE/$ASSET"
curl -fsSL -o "$TMP/checksums.txt" "$BASE/checksums.txt"
(cd "$TMP" && grep " $ASSET\$" checksums.txt | shasum -a 256 -c -) >/dev/null || { echo "checksum mismatch" >&2; exit 1; }
tar -xzf "$TMP/$ASSET" -C "$TMP"
if [ -z "${BIN_DIR:-}" ]; then
  if [ -w /usr/local/bin ]; then BIN_DIR=/usr/local/bin; else BIN_DIR="$HOME/.local/bin"; fi
fi
mkdir -p "$BIN_DIR"
install -m 0755 "$TMP/claude-cleaner" "$BIN_DIR/claude-cleaner"
echo "Installed $("$BIN_DIR/claude-cleaner" -version) to $BIN_DIR/claude-cleaner"
case ":$PATH:" in *":$BIN_DIR:"*) ;; *) echo "Note: add $BIN_DIR to your PATH" ;; esac
