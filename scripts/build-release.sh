#!/bin/sh
# Cross-compile delegate for every supported platform into dist/:
#   delegate_<os>_<arch>.tar.gz (zip on Windows) and checksums.txt.
# Asset names carry no version, so .../releases/latest/download/<name> always
# points at the newest build.
set -eu
VERSION=${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
cd "$(dirname "$0")/.."
rm -rf dist && mkdir -p dist/stage

for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os=${target%/*} arch=${target#*/}
  exe=delegate; [ "$os" = windows ] && exe=delegate.exe
  dir=dist/stage/delegate_${os}_${arch}
  mkdir -p "$dir"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X main.version=$VERSION" -o "$dir/$exe" ./cmd/delegate
  cp README.md README.ru.md "$dir/" 2>/dev/null || true
  [ -f LICENSE ] && cp LICENSE "$dir/"
  if [ "$os" = windows ]; then
    (cd "$dir" && zip -q -r "../../delegate_${os}_${arch}.zip" .)
  else
    tar -C "$dir" -czf "dist/delegate_${os}_${arch}.tar.gz" .
  fi
  echo "built $os/$arch"
done
rm -rf dist/stage
(cd dist && if command -v sha256sum >/dev/null; then sha256sum ./*.tar.gz ./*.zip; else shasum -a 256 ./*.tar.gz ./*.zip; fi | sed 's| \./| |' > checksums.txt)
cat dist/checksums.txt
