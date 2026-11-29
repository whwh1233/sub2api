"""Produce D1 versions of the live Caddyfile and ufw before*.rules (idempotent)."""
import sys
MARK = "# sub2api-d1"
def caddy(src):
    if MARK in src: return src
    assert src.startswith("{\n"), "global options block expected at top"
    end = src.index("\n}\n")  # end of the global block
    servers = ("\n\t" + MARK + ": direct :8080 clients reach Caddy here via the iptables REDIRECT\n"
               "\tservers :8093 {\n\t\tprotocols h1 h2c\n\t}\n")
    src = src[:end] + "\n" + servers + src[end:]
    site = ("\n" + MARK + ": public :8080 traffic (redirected), same backend as before, no proxy timeouts\n"
            "http://:8093 {\n\timport access-log\n\treverse_proxy 127.0.0.1:8080 {\n\t\tflush_interval -1\n\t}\n}\n")
    return src.rstrip("\n") + "\n" + site
def ufw(src, chain):
    if MARK in src: return src
    anchor = "-A %s -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT\n" % chain
    assert anchor in src, "anchor missing for " + chain
    line = ("\n" + MARK + ": accept only connections REDIRECTed from :8080 (8093 stays closed to direct access)\n"
            "-A %s -p tcp --dport 8093 -m conntrack --ctstate DNAT -j ACCEPT\n" % chain)
    return src.replace(anchor, anchor + line, 1)
kind, path_in, path_out = sys.argv[1:4]
s = open(path_in, encoding="utf-8").read()
s = caddy(s) if kind == "caddy" else ufw(s, "ufw-before-input" if kind == "ufw4" else "ufw6-before-input")
open(path_out, "w", encoding="utf-8", newline="\n").write(s)
