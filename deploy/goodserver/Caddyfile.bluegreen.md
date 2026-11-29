# goodserver Caddy changes for blue-green slots

Reflects the configuration deployed on 2026-11-29. To change it, apply to `/etc/caddy/Caddyfile` only as a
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

Only the ONE active slot is listed; `bluegreen-deploy.sh` rewrites this block
(`caddy_point_to`) during a switch and reloads Caddy gracefully. No active health
checks: an idle slot would otherwise log a failed check every interval.

```caddyfile
(sub2api_upstream) {
	to 127.0.0.1:8091
	lb_try_duration 30s
	lb_try_interval 250ms
}
```

## 3. Public port 8080 (as deployed: REDIRECT to Caddy :8093)

The legacy backend held `*:8080`, so instead of binding 8080 Caddy listens on
`:8093` and new public 8080 connections are REDIRECTed there by
`sub2api-8080-redirect.service` (scripts and ufw rule in `deploy/goodserver/d1/`).
This let the cut-over happen without restarting the backend. Nothing listens on
8080 now; binding Caddy to 8080 and removing the redirect is optional.

```caddyfile
{
	servers :8093 {
		protocols h1 h2c
	}
}

http://:8093 {
	import access-log
	reverse_proxy {
		import sub2api_upstream
		flush_interval -1
	}
}
```

## 4. Existing sites

`api.closeai.space`, `closeai.space, www.closeai.space` and `edge.closeai.space`
use `reverse_proxy { import sub2api_upstream ... }` and keep their own
sub-directives (`flush_interval -1`, `transport http { ... }`).
`webmail.closeai.space` (127.0.0.1:8082) is unrelated.

## 5. Client IPs

Behind Caddy the backend sees 127.0.0.1 as the peer, exactly like today's 443
traffic. `server.trusted_proxies` is `[]` and API-key IP ACLs already trust the
forwarded client IP (`TrustForwardedIPForAPIKeyACL`), so 8080 clients get the
same treatment as 443 clients. Caddy replaces any client-supplied
`X-Forwarded-For` from untrusted peers, so direct clients can no longer spoof it.
