#!/bin/bash
# Remove every rehearsal artifact; safe to run repeatedly.
D=/var/tmp/sub2api-rehearsal
while iptables -t nat -D PREROUTING -p tcp --dport 18094 -m comment --comment sub2api-rehearsal -j REDIRECT --to-ports 18095 2>/dev/null; do :; done
while iptables -D INPUT -p tcp --dport 18095 -m conntrack --ctstate DNAT -m comment --comment sub2api-rehearsal -j ACCEPT 2>/dev/null; do :; done
for f in caddy.pid echo.pid; do [ -f "$D/$f" ] && kill "$(cat "$D/$f")" 2>/dev/null; done
sleep 1
rm -rf "$D"
echo "remaining rules: $(iptables-save | grep -c sub2api-rehearsal)"
echo "listeners: $(ss -ltn | grep -cE ':(18094|18095|18096)\b')"
