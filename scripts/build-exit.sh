#!/usr/bin/env bash
# Build the standalone server from the exact core pinned by this checkout.
# Usage: bash scripts/build-exit.sh [windows|linux|darwin] [amd64|arm64]
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
core="$root/OpenFlux"
pin=$(git -C "$root" ls-tree HEAD OpenFlux | awk '$2 == "commit" {print $3}')
if [[ -z "$pin" || ! -f "$core/go.mod" ]] || ! git -C "$core" cat-file -e "$pin^{commit}" 2>/dev/null; then
  echo 'Missing pinned core. Run git submodule update --init OpenFlux' >&2
  exit 1
fi

os=${1:-windows}
arch=${2:-amd64}
case "$os/$arch" in
  windows/amd64|linux/amd64|linux/arm64|darwin/amd64|darwin/arm64) ;;
  *) echo "Unsupported target: $os/$arch" >&2; exit 1 ;;
esac
name="openflux-exit-$os-$arch"
if [[ "$os" == windows ]]; then name+=.exe; fi
out="$root/build/server"
mkdir -p "$out"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
git -C "$core" -c core.autocrlf=false archive "$pin" | tar -xf - -C "$tmp"
(
  cd "$tmp"
  git apply --no-index --whitespace=error-all "$root/server/core.patch"
  cp "$root"/server/exit_dns*.go "$root"/server/exit_tcp*.go "$root/server/exit_mtu_test.go" tunnel/
  cp "$root/server/exit_session_test.go" "$root"/server/exit_queue*.go transport/
  cp "$root"/server/volga_exit*.go transport/yandex/
  cp "$root/server/volga_registry_test.go" transport/registry/
  export CGO_ENABLED=0
  unset GOOS GOARCH
  go test -mod=readonly -buildvcs=false -count=1 -run '^(TestExitDNS|TestExitTCP|TestVolgaExit|TestExitProtectActive)' ./transport ./tunnel ./transport/yandex ./transport/registry
  if [[ "${OPENFLUX_TEST_RELAY:-0}" == 1 ]]; then
    go test -mod=readonly -buildvcs=false -count=1 -tags exitrelaytest -run '^TestVolgaExit(RelayLoss|WebLoad|Rate)$' -v ./tunnel
  fi
  GOOS="$os" GOARCH="$arch" go build -mod=readonly -buildvcs=false -trimpath -ldflags '-s -w' -o "$out/$name" .
)
echo "Built $out/$name (OpenFlux $pin)"
