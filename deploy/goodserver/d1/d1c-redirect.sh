#!/bin/bash
# D1c: the actual switch. NEW connections to public :8080 go to Caddy :8093 -> same old sub2api. Existing ones are untouched.
set -euo pipefail
D=$(cd "$(dirname "$0")" && pwd)
[ "$(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:8093/health)" = 200 ] || { echo "ERROR: Caddy :8093 not healthy" >&2; exit 1; }
iptables -S ufw-before-input | grep -q -- '--dport 8093' || { echo "ERROR: ufw accept rule missing" >&2; exit 1; }
echo "direct 8080 conns before: $(ss -Htn state established '( sport = :8080 )' | grep -vc '127.0.0.1')"
install -m 0644 "$D/sub2api-8080-redirect.service" /etc/systemd/system/sub2api-8080-redirect.service
systemctl daemon-reload
systemctl enable --now sub2api-8080-redirect
iptables -t nat -S PREROUTING | grep sub2api-8080-redirect
ip6tables -t nat -S PREROUTING | grep sub2api-8080-redirect
