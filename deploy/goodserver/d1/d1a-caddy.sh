#!/bin/bash
# D1a: Caddy also listens on :8093 (h1+h2c) -> 127.0.0.1:8080. Not reachable from outside yet (ufw blocks 8093).
set -euo pipefail
D=$(cd "$(dirname "$0")" && pwd); TS=$(date +%Y%m%dT%H%M%S); C=/etc/caddy/Caddyfile; CADDY=/usr/local/lib/caddy/caddy-2.11.4
systemctl is-active --quiet caddy && systemctl is-active --quiet sub2api
if grep -q sub2api-d1 "$C"; then echo "already applied"; else
  ss -ltn | grep -qE ':8093\b' && { echo "ERROR: 8093 busy" >&2; exit 1; }
  cp -a "$C" "/etc/caddy/Caddyfile.before-d1-$TS"
  python3 "$D/edit_configs.py" caddy "$C" "$C.d1.new"
  "$CADDY" validate --config "$C.d1.new" --adapter caddyfile >/dev/null 2>&1 || { echo "ERROR: validate failed" >&2; rm -f "$C.d1.new"; exit 1; }
  chown --reference="$C" "$C.d1.new"; chmod --reference="$C" "$C.d1.new"; mv -f "$C.d1.new" "$C"
  systemctl reload caddy
  echo "backup: /etc/caddy/Caddyfile.before-d1-$TS"
fi
sleep 2
for i in 1 2 3; do echo "local 8093 /health: $(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:8093/health)"; done
echo "443 site: $(curl -s -o /dev/null -m 8 -w '%{http_code}' --resolve closeai.space:443:127.0.0.1 https://closeai.space/health)"
