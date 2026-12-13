#!/usr/bin/env bash
# End-to-end check with a real sing-box client.
#
# Starts the Caddy binary built by ../build.sh as a naive server, starts the
# official sing-box release with a naive outbound that has UDP over TCP enabled,
# and sends UDP datagrams through it to a local echo server.
#
# Needs Go, curl and tar. Runs entirely on 127.0.0.0/8, on unprivileged ports,
# so it works as a normal user. Linux amd64 only.
#
#   CADDY             Caddy binary to test (default: ../dist/caddy-linux-amd64)
#   SINGBOX_VERSION   sing-box release to use, e.g. 1.14.9 (default: latest)
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
caddy=${CADDY:-$root/dist/caddy-linux-amd64}
tmp=$(mktemp -d)
pids=()

cleanup() {
  for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$tmp"
}
trap cleanup EXIT

fail() {
  echo "FAIL: $1" >&2
  echo "--- caddy log" >&2;    tail -n 30 "$tmp/caddy.log" >&2 || true
  echo "--- sing-box log" >&2; tail -n 30 "$tmp/sing-box.log" >&2 || true
  exit 1
}

# --- sing-box client -----------------------------------------------------------
version=${SINGBOX_VERSION:-}
if [ -z "$version" ]; then
  latest=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/SagerNet/sing-box/releases/latest)
  version=${latest##*/v}
fi
echo "sing-box $version"
curl -fsSL "https://github.com/SagerNet/sing-box/releases/download/v$version/sing-box-$version-linux-amd64.tar.gz" \
  | tar -xz -C "$tmp"
singbox=$tmp/sing-box-$version-linux-amd64/sing-box

# --- UDP echo servers ----------------------------------------------------------
(cd "$root/test/udpecho" && go build -o "$tmp/udpecho" main.go)
"$tmp/udpecho" serve 127.0.0.1:9999 127.0.0.2:9999 &
pids+=($!)

# --- Caddy as the naive server -------------------------------------------------
# The ACL allows 127.0.0.1 only, so 127.0.0.2 doubles as the "forbidden" target.
# https_port makes 8443 "the HTTPS port", so the site address below is the same
# shape as the production one (":443, example.com") without needing port 443.
export XDG_DATA_HOME=$tmp/data XDG_CONFIG_HOME=$tmp/config
cat > "$tmp/Caddyfile" <<'EOF'
{
	admin off
	https_port 8443
	auto_https disable_redirects
	skip_install_trust
	order forward_proxy first
}

:8443, uot.test {
	tls internal
	forward_proxy {
		basic_auth smoke smoke-password
		hide_ip
		hide_via
		probe_resistance
		acl {
			allow 127.0.0.1/32
			deny all
		}
	}
	respond "plain web server"
}
EOF
"$caddy" run --config "$tmp/Caddyfile" --adapter caddyfile > "$tmp/caddy.log" 2>&1 &
caddy_pid=$!
pids+=("$caddy_pid")

ca=$XDG_DATA_HOME/caddy/pki/authorities/local/root.crt
ready=
for _ in $(seq 50); do
  kill -0 "$caddy_pid" 2>/dev/null || fail "Caddy exited during startup"
  if [ -s "$ca" ] && (exec 3<>/dev/tcp/127.0.0.1/8443) 2>/dev/null; then
    ready=1
    break
  fi
  sleep 0.2
done
[ -n "$ready" ] || fail "Caddy did not start listening on 127.0.0.1:8443"

# --- sing-box: four UDP entry points, each forwarded through the naive server --
cat > "$tmp/sing-box.json" <<EOF
{
  "log": { "level": "info" },
  "inbounds": [
    { "type": "direct", "tag": "v2",         "listen": "127.0.0.1", "listen_port": 5301, "network": "udp", "override_address": "127.0.0.1", "override_port": 9999 },
    { "type": "direct", "tag": "v2-connect", "listen": "127.0.0.1", "listen_port": 5302, "network": "udp", "override_address": "127.0.0.1", "override_port": 9999 },
    { "type": "direct", "tag": "v1",         "listen": "127.0.0.1", "listen_port": 5303, "network": "udp", "override_address": "127.0.0.1", "override_port": 9999 },
    { "type": "direct", "tag": "v2-denied",  "listen": "127.0.0.1", "listen_port": 5304, "network": "udp", "override_address": "127.0.0.2", "override_port": 9999 }
  ],
  "outbounds": [
    {
      "type": "naive", "tag": "naive-v2",
      "server": "127.0.0.1", "server_port": 8443,
      "username": "smoke", "password": "smoke-password",
      "udp_over_tcp": { "enabled": true, "version": 2 },
      "tls": { "enabled": true, "server_name": "uot.test", "certificate_path": "$ca" }
    },
    {
      "type": "naive", "tag": "naive-v1",
      "server": "127.0.0.1", "server_port": 8443,
      "username": "smoke", "password": "smoke-password",
      "udp_over_tcp": { "enabled": true, "version": 1 },
      "tls": { "enabled": true, "server_name": "uot.test", "certificate_path": "$ca" }
    }
  ],
  "route": {
    "rules": [
      { "inbound": "v2-connect", "action": "route-options", "udp_connect": true },
      { "inbound": "v1", "outbound": "naive-v1" }
    ],
    "final": "naive-v2"
  }
}
EOF
"$singbox" run -c "$tmp/sing-box.json" > "$tmp/sing-box.log" 2>&1 &
pids+=($!)
sleep 2
kill -0 "${pids[-1]}" 2>/dev/null || fail "sing-box did not start"

# --- checks --------------------------------------------------------------------
expect_echo() {
  local name=$1 port=$2 reply
  reply=$("$tmp/udpecho" ask "127.0.0.1:$port" "hello via $name") || fail "$name: no reply"
  [ "$reply" = "hello via $name" ] || fail "$name: got '$reply'"
  echo "ok   $name"
}

expect_echo "UoT v2, destination per packet" 5301
expect_echo "UoT v2, connect mode" 5302
expect_echo "UoT v1" 5303

if "$tmp/udpecho" ask 127.0.0.1:5304 "must not arrive" > /dev/null; then
  fail "a destination forbidden by the ACL was reachable"
fi
echo "ok   destination forbidden by the ACL is dropped"

body=$(curl -fsS --cacert "$ca" --resolve uot.test:8443:127.0.0.1 https://uot.test:8443/)
[ "$body" = "plain web server" ] || fail "ordinary HTTPS request got '$body'"
echo "ok   ordinary HTTPS requests still reach the site"

echo "PASS"
