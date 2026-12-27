#!/usr/bin/env sh
# vah installer for Linux / macOS
# Usage: curl -fsSL https://raw.githubusercontent.com/vitjaz/vah/master/install.sh | sh
set -eu

REPO="vitjaz/vah"
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)
case "$OS" in
  linux) goos=linux ;;
  darwin) goos=darwin ;;
  *) echo "unsupported OS: $OS" >&2; exit 1 ;;
esac
case "$ARCH" in
  x86_64|amd64) goarch=amd64 ;;
  arm64|aarch64) goarch=arm64 ;;
  *) echo "unsupported arch: $ARCH" >&2; exit 1 ;;
esac

DEST="${VAH_INSTALL_DIR:-$HOME/.local/bin}"
mkdir -p "$DEST"
URL="https://github.com/$REPO/releases/latest/download/vah-${goos}-${goarch}"
echo "Downloading $URL ..."
curl -fsSL "$URL" -o "$DEST/vah.tmp"
chmod +x "$DEST/vah.tmp"
mv "$DEST/vah.tmp" "$DEST/vah"
echo "Installed $DEST/vah"
"$DEST/vah" version
case ":$PATH:" in
  *":$DEST:"*) ;;
  *) echo "Note: $DEST is not in your PATH. Add: export PATH=\"$DEST:\$PATH\"" ;;
esac
