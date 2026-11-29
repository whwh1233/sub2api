#!/bin/bash
# bluegreen-deploy.sh — zero-downtime deploys on goodserver.
#
# Topology (after the one-time cut-over in docs/upgrade-plan-v0.2.26-20261129.md):
#   Caddy :8080 (plain HTTP / h2c) and the :443 sites
#     -> reverse_proxy 127.0.0.1:8091 127.0.0.1:8092 (lb_policy first + health checks)
#   systemd sub2api-slot@8091 / sub2api-slot@8092, each with its own binary in
#     /root/sub2api/backend/slots/<port>/sub2api-linux
#
# Usage (root on goodserver, from anywhere):
#   bash /root/sub2api/deploy/goodserver/bluegreen-deploy.sh status
#   bash /root/sub2api/deploy/goodserver/bluegreen-deploy.sh deploy     # git pull + start idle slot + drain active
#   bash /root/sub2api/deploy/goodserver/bluegreen-deploy.sh rollback   # start the other slot's (previous) binary + drain current
#
# The draining slot keeps serving in-flight requests for up to
# SERVER_SHUTDOWN_TIMEOUT (600 s) after its listener closes; Caddy sends new
# requests to the healthy slot. Every step exits non-zero on failure and leaves
# the currently active slot running.

set -euo pipefail

REPO_DIR="${REPO_DIR:-/root/sub2api}"
BACKEND_DIR="$REPO_DIR/backend"
SLOTS_DIR="$BACKEND_DIR/slots"
ARTIFACT="$BACKEND_DIR/sub2api-linux.gz"
CHECKSUM="$BACKEND_DIR/sub2api-linux.sha256"
PORTS=(8091 8092)
HEALTH_TIMEOUT="${HEALTH_TIMEOUT:-120}"

unit() { echo "sub2api-slot@$1"; }

slot_active() { systemctl is-active --quiet "$(unit "$1")"; }

other_port() { if [ "$1" = "${PORTS[0]}" ]; then echo "${PORTS[1]}"; else echo "${PORTS[0]}"; fi; }

active_ports() {
    local p out=()
    for p in "${PORTS[@]}"; do
        if slot_active "$p"; then out+=("$p"); fi
    done
    echo "${out[@]:-}"
}

http_code() { curl -s -o /dev/null -m 5 -w '%{http_code}' "$1" 2>/dev/null || true; }

# Health gate: /health 200, / 200 text/html, and every JS/CSS asset in the HTML 200.
gate() {
    local port="$1" base="http://127.0.0.1:$1" deadline=$((SECONDS + HEALTH_TIMEOUT))
    until [ "$(http_code "$base/health")" = "200" ]; do
        if [ $SECONDS -ge $deadline ]; then
            echo "ERROR: slot $port /health not ready within ${HEALTH_TIMEOUT}s" >&2
            return 1
        fi
        sleep 1
    done
    local html ctype asset
    ctype="$(curl -s -o /dev/null -m 10 -w '%{content_type}' "$base/")"
    case "$ctype" in text/html*) ;; *) echo "ERROR: slot $port / content-type=$ctype" >&2; return 1 ;; esac
    [ "$(http_code "$base/setup/status")" = "200" ] || { echo "ERROR: slot $port /setup/status" >&2; return 1; }
    html="$(curl -s -m 10 "$base/")"
    local count=0
    for asset in $(printf '%s' "$html" | grep -oE '(src|href)="/[^"]+\.(js|css)"' | sed -E 's/^(src|href)="//; s/"$//' | sort -u); do
        local size
        size="$(curl -s -o /dev/null -m 10 -w '%{http_code} %{size_download}' "$base$asset")"
        if [ "${size%% *}" != "200" ] || [ "${size##* }" = "0" ]; then
            echo "ERROR: slot $port asset $asset -> $size" >&2
            return 1
        fi
        count=$((count + 1))
    done
    [ "$count" -gt 0 ] || { echo "ERROR: slot $port HTML references no JS/CSS assets" >&2; return 1; }
    echo "  slot $port gate OK (/health, /, /setup/status, $count assets)"
}

stage_binary() {
    local port="$1" dir="$SLOTS_DIR/$1"
    [ -s "$ARTIFACT" ] || { echo "ERROR: missing $ARTIFACT" >&2; exit 1; }
    [ -s "$CHECKSUM" ] || { echo "ERROR: missing $CHECKSUM" >&2; exit 1; }
    gzip -t "$ARTIFACT"
    mkdir -p "$dir"
    rm -f "$dir/sub2api-linux.new"
    gzip -dc "$ARTIFACT" > "$dir/sub2api-linux.new"
    local expected actual
    expected="$(awk 'NR == 1 {print $1}' "$CHECKSUM")"
    actual="$(sha256sum "$dir/sub2api-linux.new" | awk '{print $1}')"
    [ -n "$expected" ] && [ "$actual" = "$expected" ] || {
        rm -f "$dir/sub2api-linux.new"
        echo "ERROR: SHA256 mismatch for slot $port (expected $expected got $actual)" >&2
        exit 1
    }
    chmod +x "$dir/sub2api-linux.new"
    mv -f "$dir/sub2api-linux.new" "$dir/sub2api-linux"
    echo "  slot $port binary staged, SHA256 $actual"
}

# Start $1, gate it, then drain every other active slot. On gate failure stop $1.
switch_to() {
    local target="$1" old
    [ -x "$SLOTS_DIR/$target/sub2api-linux" ] || { echo "ERROR: slot $target has no binary" >&2; exit 1; }
    systemctl start "$(unit "$target")"
    if ! gate "$target"; then
        echo "!! gate failed; stopping slot $target, active slot untouched" >&2
        systemctl stop "$(unit "$target")" || true
        exit 1
    fi
    systemctl enable --quiet "$(unit "$target")"
    for old in "${PORTS[@]}"; do
        [ "$old" = "$target" ] && continue
        if slot_active "$old"; then
            echo "  draining slot $old (in-flight requests may run up to 600s)"
            systemctl disable --quiet "$(unit "$old")" || true
            systemctl stop --no-block "$(unit "$old")"
        fi
    done
    echo "✓ active slot is now $target"
}

cmd="${1:-status}"
case "$cmd" in
    status)
        for p in "${PORTS[@]}"; do
            state="$(systemctl is-active "$(unit "$p")" 2>/dev/null || true)"
            sha="-"
            [ -f "$SLOTS_DIR/$p/sub2api-linux" ] && sha="$(sha256sum "$SLOTS_DIR/$p/sub2api-linux" | cut -c1-16)"
            echo "slot $p: $state binary=$sha health=$(http_code "http://127.0.0.1:$p/health")"
        done
        echo "repo HEAD: $(git -C "$REPO_DIR" log -1 --format='%h %s')"
        ;;
    deploy)
        read -r -a act <<< "$(active_ports)"
        if [ "${#act[@]}" -ne 1 ]; then
            echo "ERROR: expected exactly one active slot, found: ${act[*]:-none}" >&2
            exit 1
        fi
        target="$(other_port "${act[0]}")"
        if slot_active "$target"; then
            echo "ERROR: idle slot $target is still running (previous drain not finished?)" >&2
            exit 1
        fi
        echo "==== git pull ===="
        git -C "$REPO_DIR" pull --ff-only origin main
        echo "==== stage binary into slot $target ===="
        stage_binary "$target"
        echo "==== start slot $target and drain ${act[0]} ===="
        switch_to "$target"
        ;;
    rollback)
        read -r -a act <<< "$(active_ports)"
        if [ "${#act[@]}" -ne 1 ]; then
            echo "ERROR: expected exactly one active slot, found: ${act[*]:-none}" >&2
            exit 1
        fi
        target="$(other_port "${act[0]}")"
        echo "==== roll back to slot $target (previous binary) ===="
        switch_to "$target"
        ;;
    *)
        echo "usage: $0 status|deploy|rollback" >&2
        exit 2
        ;;
esac
