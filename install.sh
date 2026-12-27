#!/bin/sh
# Installs ef, the command line for Edgefort, into ~/.edgefort/bin.
#   curl -fsSL https://edgefort.net/install.sh | sh
# EDGEFORT_INSTALL sets another folder.
set -eu
base="https://edgefort.net/cli"
dir="${EDGEFORT_INSTALL:-$HOME/.edgefort/bin}"
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in
  linux|darwin) ;;
  *) echo "ef: this installer runs on Linux and macOS. On Windows, in PowerShell: irm https://edgefort.net/install.ps1 | iex" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "ef: there is no build for $(uname -m)" >&2; exit 1 ;;
esac
name="edgefort-$os-$arch"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fetch() {
  if command -v curl >/dev/null 2>&1; then curl -fsSL "$1" -o "$2"; else wget -qO "$2" "$1"; fi
}
fetch "$base/$name" "$tmp/edgefort"
fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS"
want=$(grep " $name\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/edgefort" | cut -d' ' -f1)
else
  got=$(shasum -a 256 "$tmp/edgefort" | cut -d' ' -f1)
fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "ef: the download does not match its checksum, nothing was installed" >&2
  exit 1
fi
mkdir -p "$dir"
chmod +x "$tmp/edgefort"
mv "$tmp/edgefort" "$dir/ef"
ln -sf ef "$dir/edgefort" # its name before 0.3.0, for older pipelines
echo "$("$dir/ef" version) installed: $dir/ef" >&2
if [ -z "${CI:-}" ]; then
  case ":$PATH:" in
    *":$dir:"*) ;;
    *) echo "To run it as ef, add this line to your shell's profile: export PATH=\"$dir:\$PATH\"" >&2 ;;
  esac
fi
