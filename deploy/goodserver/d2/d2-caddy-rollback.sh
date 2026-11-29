#!/bin/bash
# Send new requests back to the old service on 127.0.0.1:8080 (it must still be running).
set -euo pipefail
b=$(ls -t /etc/caddy/Caddyfile.before-d2-* | head -1)
cp -a "$b" /etc/caddy/Caddyfile && systemctl reload caddy && echo "restored $b"
