#!/usr/bin/env bash
# Build Caddy with klzgrad/forwardproxy@naive plus the UoT patch in ./patch.
#
# Needs git, Go (the version upstream asks for, currently 1.26 or newer) and
# xcaddy on PATH. Results go to ./dist. Everything fetched goes to ./work.
#
#   UPSTREAM_REF   upstream branch, tag or commit to build (default: naive)
#   ARCHES         space-separated GOARCH list (default: "amd64 arm64")
set -euo pipefail

root=$(cd "$(dirname "$0")" && pwd)
work=$root/work
dist=$root/dist
upstream_ref=${UPSTREAM_REF:-naive}
arches=${ARCHES:-amd64 arm64}

rm -rf "$work" "$dist"
mkdir -p "$work" "$dist"

# 1. Upstream plugin source.
git clone --quiet https://github.com/klzgrad/forwardproxy "$work/forwardproxy"
git -C "$work/forwardproxy" checkout --quiet "$upstream_ref"
upstream_sha=$(git -C "$work/forwardproxy" rev-parse HEAD)

# 2. The UoT patch: new files, plus a few lines hooked into the CONNECT path.
cp "$root/patch/uot.go" "$work/forwardproxy/"
cp -r "$root/patch/uotrelay" "$work/forwardproxy/"
git -C "$work/forwardproxy" apply "$root/patch/hook.patch"

# 3. Caddy at the version upstream pins, with upstream's own Caddy patches.
caddy_version=$(cat "$work/forwardproxy/CADDY_VERSION")
git -c core.autocrlf=false clone --quiet --depth 1 -b "$caddy_version" \
  https://github.com/caddyserver/caddy "$work/caddy"
git -C "$work/caddy" apply "$work/forwardproxy"/caddy-*.patch

# 4. Dependencies. The plugin is built and tested against the patched Caddy,
#    with sing at the version this repository pins.
sing_version=$(cat "$root/SING_VERSION")
(
  cd "$work/forwardproxy"
  go mod edit -replace "github.com/caddyserver/caddy/v2=$work/caddy"
  go get "github.com/sagernet/sing@$sing_version"
  go mod tidy
  go vet ./uotrelay/
  go test -count=1 ./uotrelay/
)

# 5. Build.
for arch in $arches; do
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch xcaddy build "$caddy_version" \
    --replace "github.com/caddyserver/caddy/v2=$work/caddy" \
    --with "github.com/caddyserver/forwardproxy=$work/forwardproxy" \
    --output "$dist/caddy-linux-$arch"
done
(cd "$dist" && sha256sum caddy-linux-* > sha256sums.txt)

cat > "$dist/build-info.txt" <<EOF
caddy: $caddy_version
forwardproxy: klzgrad/forwardproxy@$upstream_sha
sing: $sing_version
EOF
cat "$dist/build-info.txt"
