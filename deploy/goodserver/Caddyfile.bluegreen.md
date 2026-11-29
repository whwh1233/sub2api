# goodserver Caddy changes for blue-green slots

Generated for the 2026-11 cut-over. Apply to `/etc/caddy/Caddyfile` only as a
separately confirmed release step: copy the live file to a timestamped backup,
edit, run `caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile`,
show the diff, then `systemctl reload caddy`.

## 1. Global options block (merge into the existing top-level `{ ... }`)

Direct clients on port 8080 may use prior-knowledge HTTP/2 cleartext (the
backend had `server.h2c.enabled: true`), so the plain listener must accept h2c:

```caddyfile
{
	servers :8080 {
		protocols h1 h2c
	}
}
```

## 2. Shared upstream snippet (top level, after the global block)

```caddyfile
(sub2api_upstream) {
	to 127.0.0.1:8091 127.0.0.1:8092
	lb_policy first
	lb_try_duration 30s
	lb_try_interval 250ms
	fail_duration 10s
	health_uri /health
	health_interval 2s
	health_timeout 2s
}
```

`lb_policy first` sends everything to the first healthy slot. A slot that is
draining has already closed its listener, fails health checks within ~2 s, and
connection-refused retries move to the other slot inside `lb_try_duration`.

## 3. Public plain-HTTP listener replacing the backend's own `*:8080`

Keeps direct clients (for example user 665 on 173.231.31.50) on the same
IP:port with no client change. No read/write timeout, matching the previous
direct connection.

```caddyfile
http://:8080 {
	reverse_proxy {
		import sub2api_upstream
		flush_interval -1
	}
}
```

## 4. Existing sites

In `api.closeai.space`, `closeai.space, www.closeai.space` and
`edge.closeai.space`, replace `reverse_proxy 127.0.0.1:8080 {` with:

```caddyfile
	reverse_proxy {
		import sub2api_upstream
```

and keep each site's existing sub-directives (`flush_interval -1`, the
`transport http { ... }` block). `webmail.closeai.space` (127.0.0.1:8082) is
unrelated and must not change.

## 5. Client IPs

Behind Caddy the backend sees 127.0.0.1 as the peer, exactly like today's 443
traffic. `server.trusted_proxies` is `[]` and API-key IP ACLs already trust the
forwarded client IP (`TrustForwardedIPForAPIKeyACL`), so 8080 clients get the
same treatment as 443 clients. Caddy replaces any client-supplied
`X-Forwarded-For` from untrusted peers, so direct clients can no longer spoof it.
