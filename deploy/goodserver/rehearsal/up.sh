#!/bin/bash
# Rehearsal only: test ports 18094 -> 18095. Does not touch 8080, the live Caddy or ufw files.
set -euo pipefail
D=/var/tmp/sub2api-rehearsal
mkdir -p "$D/storage"
cd "$D"
ss -ltn | grep -qE ':(18094|18095|18096)\b' && { echo "ERROR: test port busy" >&2; exit 1; }
/usr/local/lib/caddy/caddy-2.11.4 validate --config "$D/Caddyfile.rehearsal" --adapter caddyfile > validate.log 2>&1 || { echo "ERROR: caddy validate failed"; cat validate.log; exit 1; }
nohup python3 echo.py > echo.log 2>&1 & echo $! > echo.pid
XDG_DATA_HOME="$D/storage" XDG_CONFIG_HOME="$D/storage" nohup /usr/local/lib/caddy/caddy-2.11.4 run --config "$D/Caddyfile.rehearsal" --adapter caddyfile > caddy.log 2>&1 & echo $! > caddy.pid
sleep 2
kill -0 "$(cat caddy.pid)" && kill -0 "$(cat echo.pid)" || { echo "ERROR: temp process failed"; cat caddy.log; exit 1; }
iptables -t nat -I PREROUTING 1 -p tcp --dport 18094 -m comment --comment sub2api-rehearsal -j REDIRECT --to-ports 18095
iptables -I INPUT 1 -p tcp --dport 18095 -m conntrack --ctstate DNAT -m comment --comment sub2api-rehearsal -j ACCEPT
echo "UP: caddy pid $(cat caddy.pid), echo pid $(cat echo.pid)"
iptables -t nat -S PREROUTING | grep sub2api-rehearsal
iptables -S INPUT | grep sub2api-rehearsal
