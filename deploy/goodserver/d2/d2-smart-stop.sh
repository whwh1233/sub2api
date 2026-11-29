#!/bin/bash
# D2-6: stop the old sub2api.service at a quiet moment.
# A connection to old :8080 counts as busy if it sent data <2s ago (streaming) or
# received request bytes more recently than it last sent (waiting to answer).
# Stops as soon as busy <= LIMIT (default 2); after DEADLINE seconds (default 600) LIMIT becomes 4.
set -u
LIMIT=${LIMIT:-2}; DEADLINE=${DEADLINE:-600}; start=$SECONDS; min=999
[ "$(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:8091/health)" = 200 ] || { echo "ERROR: new slot unhealthy, abort"; exit 1; }
busy() { ss -Htin state established '( sport = :8080 )' | python3 -c '
import sys,re
L=sys.stdin.read().split("\n"); b=0; n=0
for i,l in enumerate(L[:-1]):
    if not re.match(r"^\S", l) and not re.match(r"^\d", l.strip()): continue
    if "lastsnd" in l: continue
    info=L[i+1]; s=re.search(r"lastsnd:(\d+)",info); r=re.search(r"lastrcv:(\d+)",info)
    if not s or not r: continue
    n+=1; s=int(s.group(1)); r=int(r.group(1))
    if s<2000 or r<s: b+=1
print(b, n)'; }
while :; do
  read b n < <(busy); [ "$b" -lt "$min" ] && min=$b
  lim=$LIMIT; [ $((SECONDS-start)) -ge "$DEADLINE" ] && lim=4
  if [ "$b" -le "$lim" ]; then
    echo "$(date +%H:%M:%S.%N | cut -c1-12) busy=$b of $n conns (limit $lim) -> stopping old service"
    systemctl stop sub2api; systemctl disable --quiet sub2api
    echo "$(date +%H:%M:%S) old service: $(systemctl is-active sub2api) / $(systemctl is-enabled sub2api 2>/dev/null)"
    break
  fi
  if [ $(( (SECONDS-start) % 30 )) -eq 0 ]; then echo "$(date +%H:%M:%S) waiting: busy=$b of $n (min seen $min)"; sleep 1; fi
  sleep 0.5
done
sleep 2
echo "8080 public path -> $(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:8093/health)  new slot -> $(curl -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:8091/health)"
echo "remaining direct conns: $(ss -Htn state established '( sport = :8080 )' | wc -l)"
