#!/bin/bash
# Run on the client side (not on goodserver). Bypasses local proxies.
H=${1:-152.53.166.144}
c() { curl --noproxy '*' -s -m 10 "$@"; }
echo "1 http1 via 18094 /health : $(c -o /dev/null -w '%{http_code} %{http_version}' http://$H:18094/health)"
echo "2 h2c  via 18094 /health : $(c --http2-prior-knowledge -o /dev/null -w '%{http_code} %{http_version}' http://$H:18094/health)"
echo "3 client IP seen upstream: $(c http://$H:18094/__echo)"
echo "4 stream chunk timing    :"; c -N http://$H:18094/__echo/stream | while read -r l; do [ -n "$l" ] && echo "   recv $(date +%s.%N | cut -c1-14) $l"; done
echo "5 direct 18095 (expect timeout/000): $(c -m 6 -o /dev/null -w '%{http_code} exit=%{exitcode}' http://$H:18095/health)"
echo "6 live 8080 untouched    : $(c -o /dev/null -w '%{http_code}' http://$H:8080/health)"
