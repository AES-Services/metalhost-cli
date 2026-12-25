#!/usr/bin/env bash
# Install the metalhost CLI on macOS or Linux.
# Usage:
#   curl -fsSL https://metalhost.com/install-cli.sh | bash
#   curl -fsSL https://metalhost.com/install-cli.sh | INSTALL_DIR=~/.local/bin bash
#   curl -fsSL https://metalhost.com/install-cli.sh | VERSION=v1.3.0 bash
set -euo pipefail

REPO="AES-Services/metalhost-cli"
BINARY="metalhost"

err() { echo "metalhost install: $*" >&2; exit 1; }

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || err "required command not found: $1"
}

need_cmd curl
need_cmd tar
need_cmd uname

OS="$(uname -s)"
ARCH="$(uname -m)"

case "$OS" in
  Darwin) platform_os="darwin" ;;
  Linux)  platform_os="linux" ;;
  *) err "unsupported OS: $OS (macOS and Linux only)" ;;
esac

case "$ARCH" in
  x86_64|amd64)  platform_arch="x86_64" ;;
  aarch64|arm64) platform_arch="arm64" ;;
  armv7l|armv6l) platform_arch="armv7" ;;
  i386|i686)     platform_arch="i386" ;;
  *) err "unsupported CPU architecture: $ARCH" ;;
esac

if [ -n "${VERSION:-}" ]; then
  tag="${VERSION#v}"
  tag="v${tag}"
else
  tag="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
    | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1)"
  [ -n "$tag" ] || err "could not resolve latest release tag"
fi

version="${tag#v}"
archive="${BINARY}_${version}_${platform_os}_${platform_arch}.tar.gz"
base_url="https://github.com/${REPO}/releases/download/${tag}"
archive_url="${base_url}/${archive}"
checksums_url="${base_url}/checksums.txt"

tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

echo "→ Installing metalhost ${tag} (${platform_os}/${platform_arch})"

curl -fsSL "$archive_url" -o "${tmpdir}/${archive}" \
  || err "download failed: ${archive_url}"

curl -fsSL "$checksums_url" -o "${tmpdir}/checksums.txt" \
  || err "download failed: ${checksums_url} (nothing was installed, because the download cannot be checked)"

if command -v sha256sum >/dev/null 2>&1; then
  sha256_check() { sha256sum -c -; }
elif command -v shasum >/dev/null 2>&1; then
  sha256_check() { shasum -a 256 -c -; }
else
  err "required command not found: sha256sum or shasum"
fi
(
  cd "$tmpdir"
  grep -F " ${archive}" checksums.txt | sha256_check >/dev/null \
    || err "checksum verification failed"
)
echo "→ Checksum verified"

tar -xzf "${tmpdir}/${archive}" -C "$tmpdir" "$BINARY"
[ -f "${tmpdir}/${BINARY}" ] || err "archive did not contain ${BINARY} binary"

install_dir="${INSTALL_DIR:-}"
if [ -z "$install_dir" ]; then
  if [ -w "/usr/local/bin" ] 2>/dev/null; then
    install_dir="/usr/local/bin"
  else
    install_dir="${HOME}/.local/bin"
  fi
fi

mkdir -p "$install_dir"
target="${install_dir}/${BINARY}"

if [ -e "$target" ] && [ ! -w "$target" ]; then
  err "cannot write to ${target} — re-run with sudo or set INSTALL_DIR"
fi

install -m 0755 "${tmpdir}/${BINARY}" "$target"
echo "→ Installed ${target}"
echo -n "→ "
"${target}" version

on_path=0
case ":${PATH}:" in
  *":${install_dir}:"*) on_path=1 ;;
esac

if [ "$on_path" -eq 0 ] || ! command -v "$BINARY" >/dev/null 2>&1; then
  rcfile=""
  case "${SHELL:-}" in
    */zsh) rcfile="$HOME/.zshrc" ;;
    */bash) rcfile="$HOME/.bashrc" ;;
  esac
  echo ""
  echo "The binary is installed, but ${install_dir} is not on PATH in this"
  echo "shell. curl | bash cannot update your current session — run:"
  echo "  export PATH=\"${install_dir}:\$PATH\""
  echo "  ${BINARY} version"
  if [ -n "$rcfile" ]; then
    echo "To persist it, add that export line to ${rcfile}."
  else
    echo "To persist it, add that export line to your shell startup file."
  fi
fi
