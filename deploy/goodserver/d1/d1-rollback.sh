#!/bin/bash
# Roll back D1. "redirect" = only stop sending new 8080 connections to Caddy (instant, enough in an emergency).
# "all" = also restore the pre-D1 Caddyfile and ufw files from the newest backups.
set -uo pipefail
systemctl disable --now sub2api-8080-redirect 2>/dev/null
rm -f /etc/systemd/system/sub2api-8080-redirect.service; systemctl daemon-reload
echo "redirect rules left: $(iptables-save -t nat | grep -c sub2api-8080-redirect) / v6 $(ip6tables-save -t nat | grep -c sub2api-8080-redirect)"
[ "${1:-redirect}" = all ] || exit 0
for f in before.rules before6.rules; do b=$(ls -t /etc/ufw/$f.before-d1-* 2>/dev/null | head -1); [ -n "$b" ] && cp -a "$b" /etc/ufw/$f && echo "restored $f from $b"; done
ufw reload
b=$(ls -t /etc/caddy/Caddyfile.before-d1-* 2>/dev/null | head -1); [ -n "$b" ] && cp -a "$b" /etc/caddy/Caddyfile && systemctl reload caddy && echo "restored Caddyfile from $b"
