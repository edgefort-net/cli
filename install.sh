#!/bin/sh
# Installs ef, the command line for Edgefort, into ~/.edgefort/bin, and makes it run as "ef" in every terminal.
#   curl -fsSL https://edgefort.net/install.sh | sh
# EDGEFORT_INSTALL sets another folder; EDGEFORT_NO_PATH=1 leaves PATH and your shell's profile alone. To remove it:
# ef uninstall
set -eu
base="https://edgefort.net/cli"
mark="# ef, the command line for Edgefort"

say() { echo "$*" >&2; }
fail() { say "ef: $*"; exit 1; }

# fetch gets an address into a file; with "bar" it shows how far it is
fetch() {
  if command -v curl >/dev/null 2>&1; then
    how=-sS
    if [ "${3:-}" = bar ] && [ -t 2 ]; then how=-#; fi
    curl -fL $how --connect-timeout 15 --speed-time 30 --speed-limit 1000 --retry 2 -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    how=
    if [ "${3:-}" = bar ] && [ -t 2 ] && wget --help 2>&1 | grep -q -- --show-progress; then how=--show-progress; fi
    wget -q $how -T 30 -O "$2" "$1"
  else
    fail "this needs curl or wget"
  fi
}

# on_path makes "ef" run everywhere. A link in a folder that is on the PATH already works in this terminal too; without
# one, the shell's profile gets a line, and "here" is what to run for this terminal.
here=
on_path() {
  if [ "${EDGEFORT_NO_PATH:-}" = 1 ]; then return 0; fi
  case ":$PATH:" in *":$dir:"*) return 0 ;; esac
  for d in "$HOME/.local/bin" "$HOME/bin" /usr/local/bin /opt/homebrew/bin; do
    case ":$PATH:" in *":$d:"*) ;; *) continue ;; esac
    if [ ! -d "$d" ] || [ ! -w "$d" ]; then continue; fi
    if [ "$(readlink "$d/ef" 2>/dev/null)" = "$dir/ef" ]; then return 0; fi
    if [ -e "$d/ef" ] || [ -L "$d/ef" ]; then continue; fi # another program of that name
    if ln -s "$dir/ef" "$d/ef" 2>/dev/null; then return 0; fi
  done
  if [ -n "${GITHUB_PATH:-}" ]; then echo "$dir" >> "$GITHUB_PATH"; return 0; fi
  if [ -n "${CI:-}" ]; then return 0; fi
  here="export PATH=\"$dir:\$PATH\""
  if [ "$shell" = fish ]; then here="fish_add_path \"$dir\""; mkdir -p "${rc%/*}"; fi
  add_line "$here"
}

# add_line puts a line at the end of the shell's profile, once
add_line() {
  if ! grep -qsF "$1" "$rc"; then printf '\n%s %s\n' "$1" "$mark" >> "$rc"; fi
}

# tab makes the Tab key show the commands: the script for it stands in a file, which the shell's profile loads
tab() {
  case "$shell" in
    zsh|bash)
      file="$HOME/.edgefort/completion.$shell"
      mkdir -p "$HOME/.edgefort" && "$dir/ef" completion "$shell" > "$file"
      add_line "[ ! -f \"$file\" ] || . \"$file\"" ;;
    fish)
      mkdir -p "$HOME/.config/fish/completions" && "$dir/ef" completion fish > "$HOME/.config/fish/completions/ef.fish" ;;
    *) return 1 ;;
  esac
}

main() {
  dir="${EDGEFORT_INSTALL:-$HOME/.edgefort/bin}"
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case "$os" in
    linux) system=Linux ;;
    darwin) system=macOS ;;
    *) fail "this installer runs on Linux and macOS. On Windows, in PowerShell: irm https://edgefort.net/install.ps1 | iex" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) fail "there is no build for $(uname -m)" ;;
  esac
  name="edgefort-$os-$arch"
  shell="${SHELL:-}"
  shell="${shell##*/}"
  case "$shell" in
    zsh) rc="${ZDOTDIR:-$HOME}/.zshrc" ;;
    bash) if [ "$os" = darwin ]; then rc="$HOME/.bash_profile"; else rc="$HOME/.bashrc"; fi ;;
    fish) rc="$HOME/.config/fish/conf.d/edgefort.fish" ;;
    *) rc="$HOME/.profile" ;;
  esac
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  say "Downloading ef for $system ($arch)..."
  fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS"
  if command -v gzip >/dev/null 2>&1; then
    fetch "$base/$name.gz" "$tmp/ef.gz" bar
    gzip -dc "$tmp/ef.gz" > "$tmp/ef"
  else
    fetch "$base/$name" "$tmp/ef" bar
  fi
  want=$(grep " $name\$" "$tmp/SHA256SUMS" | cut -d' ' -f1)
  if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$tmp/ef" | cut -d' ' -f1)
  else
    got=$(shasum -a 256 "$tmp/ef" | cut -d' ' -f1)
  fi
  if [ -z "$want" ] || [ "$want" != "$got" ]; then
    fail "the download does not match its checksum, nothing was installed. Try again in a few minutes."
  fi
  mkdir -p "$dir"
  dir=$(cd "$dir" && pwd)
  chmod +x "$tmp/ef"
  mv "$tmp/ef" "$dir/ef"
  ln -sf ef "$dir/edgefort" # its name before 0.3.0, for older pipelines
  on_path
  say "$("$dir/ef" version) is installed: $dir/ef"
  if [ -n "${CI:-}" ]; then return 0; fi
  if [ -n "$here" ]; then
    say "It runs as ef in every new terminal. To use it in this one too, run:"
    say ""
    say "  $here"
    say ""
  elif [ "${EDGEFORT_NO_PATH:-}" != 1 ]; then
    hash -r
    first=$(command -v ef || true)
    if [ "$(readlink "$first" 2>/dev/null)" != "$dir/ef" ] && [ "$first" != "$dir/ef" ]; then
      say "Another program called ef comes first on your PATH: $first"
      say "Run this one as $dir/ef"
      return 0
    fi
  else
    say "Sign in with: $dir/ef login"
    return 0
  fi
  say "Sign in with: ef login"
  if tab; then say "In a new terminal, the Tab key after ef shows what it can do."; fi
}

main # the last line, so that half a download does nothing
