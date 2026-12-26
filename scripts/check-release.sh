#!/bin/sh
# Offline verification for the Linux release builder. Never touch the real user installation.
set -eu
tag=${1:?expected a release tag}
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
cd "$root"
(cd dist && sha256sum -c SHA256SUMS)
test "$(wc -l < dist/SHA256SUMS)" -eq 6
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    suffix=
    if [ "$os" = windows ]; then suffix=.exe; fi
    name="glx-$os-$arch$suffix"
    test -s "dist/$name"
    grep -Fq "  $name" dist/SHA256SUMS
  done
done
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/home" SHELL=/bin/sh GLX_DIST="$root/dist"
mkdir -p "$HOME" "$tmp/bin" "$tmp/checkout"
export PATH="$tmp/bin:$PATH"
cat > "$tmp/bin/curl" <<'STUB'
#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) output=$2; shift ;;
    https://*/download/*) name=${1##*/} ;;
  esac
  shift
done
test "$name" = "$output"
cp "$GLX_DIST/$name" "$output"
if [ "$name" != SHA256SUMS ]; then
  if [ "${GLX_CORRUPT:-}" = yes ]; then printf bad >> "$output"; fi
  wc -c < "$output"
fi
STUB
chmod +x "$tmp/bin/curl"
sh scripts/install.sh
glx="$HOME/.local/bin/glx"
"$glx" version | grep -F "GoLiveX $tag (linux/"
if GLX_CORRUPT=yes sh scripts/install.sh >"$tmp/failure" 2>&1; then
  echo "installer accepted a corrupt artifact" >&2
  exit 1
fi
grep -Fq 'SHA-256 verification failed' "$tmp/failure"
"$glx" version | grep -F "GoLiveX $tag (linux/"
cd "$tmp/checkout"
cat > golivex.yaml <<'YAML'
version: 1
name: legacy
server: {host: server.example.org, user: deploy, port: 22}
proxy: {type: none}
projects:
  api: {path: ., remote: /opt/api}
YAML
"$glx" config validate
"$glx" server add staging --host staging.example.org
"$glx" config validate --server staging
"$glx" server use staging
test "$("$glx" server current)" = staging
"$glx" server use default
for command in init dashboard deploy observe security recovery backup adopt; do
  "$glx" "$command" --help >/dev/null
done
"$glx" adopt prepare --help | grep -q -- '--write'
"$glx" adopt rollback --help >/dev/null
echo "Release smoke checks passed"
