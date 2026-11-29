#!/bin/bash
# D1b: ufw accepts 8093 ONLY for connections REDIRECTed from 8080 (no redirect exists yet, so nothing changes for clients).
set -euo pipefail
D=$(cd "$(dirname "$0")" && pwd); TS=$(date +%Y%m%dT%H%M%S)
for f in before.rules before6.rules; do
  P=/etc/ufw/$f
  if grep -q sub2api-d1 "$P"; then echo "$f already applied"; continue; fi
  cp -a "$P" "/etc/ufw/$f.before-d1-$TS"
  k=ufw4; [ "$f" = before6.rules ] && k=ufw6
  python3 "$D/edit_configs.py" $k "$P" "$P.d1.new"
  if [ $k = ufw4 ]; then iptables-restore --test --noflush < "$P.d1.new"; else ip6tables-restore --test --noflush < "$P.d1.new"; fi
  chown --reference="$P" "$P.d1.new"; chmod --reference="$P" "$P.d1.new"; mv -f "$P.d1.new" "$P"
  echo "backup: /etc/ufw/$f.before-d1-$TS"
done
ufw reload
iptables -S ufw-before-input | grep -- '--dport 8093'
ip6tables -S ufw6-before-input | grep -- '--dport 8093'
