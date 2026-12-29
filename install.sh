#!/usr/bin/env bash
set -euo pipefail

REPO="${RCODE_REPO:-Rohan-Dora/RCode}"
ARCH="$(uname -m)"
OS="$(uname -s)"

case "${OS}:${ARCH}" in
  *Android*:aarch64|*Linux*:aarch64)
    if [[ -n "${PREFIX:-}" && -d "$PREFIX/bin" ]]; then
      ASSET="rcode-android-arm64"
      DEST="$PREFIX/bin/rcode"
    else
      ASSET="rcode-linux-arm64"
      DEST="/usr/local/bin/rcode"
    fi
    ;;
  *Linux*:x86_64)
    ASSET="rcode-linux-amd64"
    DEST="/usr/local/bin/rcode"
    ;;
  *)
    echo "Unsupported platform: ${OS}/${ARCH}" >&2
    exit 1
    ;;
esac

URL="https://github.com/${REPO}/releases/latest/download/${ASSET}"
echo "Downloading ${ASSET} from ${REPO}..."
curl -fsSL "$URL" -o "${DEST}.tmp"
chmod 755 "${DEST}.tmp"
mv -f "${DEST}.tmp" "$DEST"
echo "Installed RCode to ${DEST}"
"$DEST" version
echo "Next: run 'rcode setup' to configure Velona or any OpenAI-compatible API."
