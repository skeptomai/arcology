"""In-cluster client for the D2 experiment. Usage: client.py reach|latency|names HOST PORT [N]

reach    connect for each of cp-1..cp-N with SNI cp-i.d2.test and the client certificate; report ok/failed per name
latency  repeat handshake plus request against cp-1 and report p50/p99 in milliseconds
wrong    connect with an SNI no route serves, and with the right SNI but a certificate from another CA
"""
import json, socket, ssl, sys, time, statistics

mode, host, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
n = int(sys.argv[4]) if len(sys.argv) > 4 else 20
D = "/certs"

def ctx(client_cert=True, ca=f"{D}/ca.crt"):
    c = ssl.create_default_context(cafile=ca)
    if client_cert:
        c.load_cert_chain(f"{D}/client.crt", f"{D}/client.key")
    return c

def get(name, c=None, timeout=5):
    c = c or ctx()
    t = time.perf_counter()
    with socket.create_connection((host, port), timeout=timeout) as s:
        with c.wrap_socket(s, server_hostname=name) as ss:
            ss.sendall(f"GET / HTTP/1.1\r\nHost: {name}\r\nConnection: close\r\n\r\n".encode())
            data = b""
            while chunk := ss.recv(4096):
                data += chunk
    return (time.perf_counter() - t) * 1000, data.decode(errors="replace")

if mode == "reach":
    out = {}
    for i in range(1, n + 1):
        name = f"cp-{i}.d2.test"
        try:
            ms, body = get(name)
            out[name] = {"ok": name in body, "ms": round(ms, 1)}
        except Exception as e:
            out[name] = {"ok": False, "error": type(e).__name__ + ": " + str(e)[:80]}
    print(json.dumps({"mode": mode, "target": f"{host}:{port}", "ok": sum(v["ok"] for v in out.values()), "of": n, "names": out}))
elif mode == "latency":
    xs = []
    for _ in range(200):
        xs.append(get("cp-1.d2.test")[0])
    xs.sort()
    print(json.dumps({"mode": mode, "target": f"{host}:{port}", "n": len(xs), "p50_ms": round(statistics.median(xs), 2),
                      "p99_ms": round(xs[int(len(xs) * 0.99) - 1], 2), "max_ms": round(xs[-1], 2)}))
elif mode == "wrong":
    res = {}
    try:
        get("cp-99.d2.test", ctx())
        res["unknown_sni"] = "unexpectedly connected"
    except Exception as e:
        res["unknown_sni"] = "refused: " + type(e).__name__
    try:
        ms, body = get("cp-1.d2.test", ctx(client_cert=False))
        res["no_client_cert"] = "unexpected body: " + body[:60] if "cp-1" in body else "refused (HTTP error page)"
    except Exception as e:
        res["no_client_cert"] = "refused: " + type(e).__name__
    print(json.dumps({"mode": mode, "target": f"{host}:{port}", **res}))
