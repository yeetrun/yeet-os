#!/usr/bin/env bash
# Run on a LAN workstation against a disposable Yeet OS host with a Linux
# bridge connected to the same DHCP-enabled LAN. The client must be off-host.
set -euo pipefail
: "${CATCH_HOST:?set CATCH_HOST to the disposable host}"
: "${YEET_LAN_BRIDGE:?set YEET_LAN_BRIDGE to its LAN bridge}"
cli=${YEET_CLI:-yeet}
work=$(mktemp -d)
name="lan-probe-$(date +%s)-$RANDOM"
cleanup() {
  "$cli" --no-tty rm --clean -y "$name" >/dev/null || echo "Remove $name from $CATCH_HOST" >&2
  rm -rf "$work"
}
trap cleanup EXIT
cd "$work"
cat >compose.yml <<YAML
services:
  probe:
    image: busybox:1.37.0
    dns: [1.1.1.1, 8.8.8.8]
    ports: ["18080:8080"]
    command:
      - sh
      - -ec
      - |
        mkdir -p /www
        httpd -p 8080 -h /www
        while true; do
          if nslookup -type=A example.org >/dev/null; then
            echo '$name' >/www/health
          else
            rm -f /www/health
          fi
          sleep 2
        done
YAML
"$cli" --no-tty run "$name" ./compose.yml --net=lan --macvlan-parent="$YEET_LAN_BRIDGE"
for ((i=0;i<30;i++)); do
  ip=$("$cli" --no-tty ip "$name" | awk '/^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/ { print; exit }') || true
  [[ -n "$ip" ]] && break
  sleep 1
done
test -n "$ip"
for ((i=0;i<20;i++)); do
  if [[ $(curl --noproxy '*' -fsS --max-time 3 "http://$ip:18080/health" 2>/dev/null) == "$name" ]]; then
    echo "Container DNS and the published LAN port passed at $ip."
    exit 0
  fi
  sleep 1
done
echo "No successful container DNS proof from $ip:18080" >&2
exit 1
