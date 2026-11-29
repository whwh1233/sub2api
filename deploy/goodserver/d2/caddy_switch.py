"""D2-4: point every sub2api site at the blue-green slots (8091/8092) instead of the old 127.0.0.1:8080."""
import sys
MARK = "# sub2api-d2"
OLD = "reverse_proxy 127.0.0.1:8080 {"
SNIPPET = (MARK + ": blue-green slots; first healthy slot wins, draining slot drops out via health checks\n"
           "(sub2api_upstream) {\n\tto 127.0.0.1:8091 127.0.0.1:8092\n\tlb_policy first\n\tlb_try_duration 30s\n"
           "\tlb_try_interval 250ms\n\tfail_duration 10s\n\thealth_uri /health\n\thealth_interval 2s\n\thealth_timeout 2s\n}\n")
src = open(sys.argv[1], encoding="utf-8").read()
if MARK not in src:
    n = src.count(OLD)
    assert n == int(sys.argv[3]), "expected %s occurrences of %r, found %d" % (sys.argv[3], OLD, n)
    lines = src.split("\n"); out = []
    for line in lines:
        if line.strip() == OLD:
            indent = line[: len(line) - len(line.lstrip())]
            out.append(indent + "reverse_proxy {"); out.append(indent + "\timport sub2api_upstream")
        else:
            out.append(line)
    src = "\n".join(out)
    end = src.index("\n}\n") + 3  # after the global options block
    src = src[:end] + "\n" + SNIPPET + src[end:]
open(sys.argv[2], "w", encoding="utf-8", newline="\n").write(src)
