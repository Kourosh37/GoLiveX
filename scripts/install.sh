#!/bin/sh
set -eu

install_glx() (
  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) echo "Unsupported OS" >&2; exit 1 ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "Unsupported architecture" >&2; exit 1 ;;
  esac
  name=glx-$os-$arch
  base=https://github.com/Kourosh37/GoLiveX/releases/latest/download
  if [ "${GLX_SOURCE:-}" = forgejo ]; then
    metadata=$(curl -fsSL --proto '=https' --max-time 30 https://git.dev37.ir/api/v1/repos/kourosh/GoLiveX/releases/latest)
    tag=$(printf '%s' "$metadata" | sed -nE 's/.*"tag_name"[[:space:]]*:[[:space:]]*"(v[0-9]+\.[0-9]+\.[0-9]+)".*/\1/p')
    [ -n "$tag" ] || { echo "No stable Forgejo release found" >&2; exit 1; }
    base="https://git.dev37.ir/kourosh/GoLiveX/releases/download/$tag"
  fi
  bin="$HOME/.local/bin"
  mkdir -p "$bin"
  tmp=$(mktemp -d "$bin/.glx.XXXXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  cd "$tmp"
  echo "GoLiveX · Installing for $os/$arch"
  echo "Fetching release checksums…"
  curl -fsSL --proto '=https' --max-time 120 "$base/SHA256SUMS" -o SHA256SUMS
  echo "Downloading $name…"
  progress=-sS
  if [ -t 2 ]; then progress=--progress-bar; fi
  bytes=$(curl -fL "$progress" --proto '=https' --max-time 120 "$base/$name" -o "$name" -w '%{size_download}')
  awk -v bytes="$bytes" 'BEGIN { printf "Downloaded %.2f MiB\n", bytes / 1048576 }'
  if command -v sha256sum >/dev/null; then
    digest=$(sha256sum "$name")
  else
    digest=$(shasum -a 256 "$name")
  fi
  grep -Fx "$digest" SHA256SUMS >/dev/null || { echo "SHA-256 verification failed" >&2; exit 1; }
  echo "✓ SHA-256 verified"
  chmod 755 "$name"
  release=$("./$name" version)
  [ ! -d "$bin/glx" ] || exit 1
  mv -f "$name" "$bin/glx"
  echo "✓ Installed $release · $bin/glx"
  case ":${PATH}:" in
    *":$bin:"*) echo "✓ PATH ready"; exit 0 ;;
  esac
  add_path() {
    if ! grep -Fxq "$line" "$1" 2>/dev/null; then
      printf '\n%s\n' "$line" >> "$1"
    fi
  }
  line='export PATH="$HOME/.local/bin:$PATH"'
  case "${SHELL:-}" in
    */zsh) add_path "${ZDOTDIR:-$HOME}/.zshrc" ;;
    */bash)
      add_path "$HOME/.bashrc"
      if [ -f "$HOME/.bash_profile" ]; then add_path "$HOME/.bash_profile"
      elif [ -f "$HOME/.bash_login" ]; then add_path "$HOME/.bash_login"
      else add_path "$HOME/.profile"; fi ;;
    */fish) fish -c 'fish_add_path "$HOME/.local/bin"' ;;
    *) add_path "$HOME/.profile" ;;
  esac
  echo "Open a new terminal to use glx."
)
install_glx
