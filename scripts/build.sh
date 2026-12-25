#!/bin/sh
set -eu
tag=${1:?expected vMAJOR.MINOR.PATCH}
printf '%s\n' "$tag" | grep -Ex 'v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)' >/dev/null || exit 1
export CGO_ENABLED=0
mkdir -p dist
set --
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    name="glx-$os-$arch"
    if [ "$os" = windows ]; then name="$name.exe"; fi
    echo "Building $name"
    GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false -ldflags="-s -w -X main.version=$tag" -o "dist/$name" ./cmd/glx
    set -- "$@" "$name"
  done
done
cd dist
sha256sum "$@" > SHA256SUMS
sha256sum -c SHA256SUMS
