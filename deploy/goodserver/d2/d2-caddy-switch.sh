#!/bin/bash
# D2-4: new requests go to the new version (slot 8091). Old service keeps running for instant rollback.
set -euo pipefail
D=$(cd "$(dirname "$0")" && pwd); TS=$(date +%Y%m%dT%H%M%S); C=/etc/caddy/Caddyfile; CADDY=/usr/local/lib/caddy/caddy-2.11.4
[ "$(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:8091/health)" = 200 ] || { echo "ERROR: slot 8091 not healthy" >&2; exit 1; }
if grep -q sub2api-d2 "$C"; then echo "already switched"; else
  cp -a "$C" "/etc/caddy/Caddyfile.before-d2-$TS"
  python3 "$D/caddy_switch.py" "$C" "$C.d2.new" 4
  "$CADDY" validate --config "$C.d2.new" --adapter caddyfile >/dev/null 2>&1 || { echo "ERROR: validate failed" >&2; rm -f "$C.d2.new"; exit 1; }
  chown --reference="$C" "$C.d2.new"; chmod --reference="$C" "$C.d2.new"; mv -f "$C.d2.new" "$C"
  systemctl reload caddy
  echo "backup: /etc/caddy/Caddyfile.before-d2-$TS"
fi
sleep 3
echo "8093 -> $(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:8093/health)  443 -> $(curl -s -o /dev/null -m 8 -w '%{http_code}' --resolve closeai.space:443:127.0.0.1 https://closeai.space/health)"
