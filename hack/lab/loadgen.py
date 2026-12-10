"""Light, steady API load against one tenant control plane, for the M14 light-load measurement (run inside the cluster, credentials in /creds).
Usage: loadgen.py HOST SECONDS RATE [WORKERS]
Each worker loops over a small mix of the calls a lightly used cluster sees: create a ConfigMap, get it, list the namespace's ConfigMaps (limit 50),
update it, delete it; one extra thread keeps a short watch open on ConfigMaps. RATE is the target total requests per second (paced across workers).
Prints one JSON line: totals, errors, achieved rate and latency percentiles (ms) over all calls."""
import http.client, json, ssl, sys, threading, time

host, dur, rate = sys.argv[1], float(sys.argv[2]), float(sys.argv[3])
workers = int(sys.argv[4]) if len(sys.argv) > 4 else 4
ctx = ssl.create_default_context(cafile="/creds/ca.crt")
ctx.load_cert_chain("/creds/tls.crt", "/creds/tls.key")
NS = "ll-load"
lock = threading.Lock(); lat = []; errs = {}; total = [0]

def conn(): return http.client.HTTPSConnection(host, 6443, context=ctx, timeout=10)

def call(c, method, path, body=None):
    t = time.time()
    try:
        c.request(method, path, json.dumps(body) if body is not None else None, {"Content-Type": "application/json"})
        r = c.getresponse(); r.read(); ok = r.status < 400
        key = None if ok else str(r.status)
    except Exception as e:
        ok = False; key = type(e).__name__
        try: c.close()
        except Exception: pass
    d = (time.time() - t) * 1000
    with lock:
        total[0] += 1; lat.append(d)
        if key: errs[key] = errs.get(key, 0) + 1
    return ok

# the namespace (ignore "already exists")
c0 = conn(); call(c0, "POST", "/api/v1/namespaces", {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": NS}})
t_end = time.time() + dur
per_worker_interval = workers / rate  # seconds between calls for one worker

def worker(i):
    c = conn(); n = 0; nxt = time.time()
    while time.time() < t_end:
        name = f"w{i}-{n}"; n += 1
        cm = {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": name}, "data": {"k": "v" * 200}}
        steps = [("POST", f"/api/v1/namespaces/{NS}/configmaps", cm),
                 ("GET", f"/api/v1/namespaces/{NS}/configmaps/{name}", None),
                 ("GET", f"/api/v1/namespaces/{NS}/configmaps?limit=50", None),
                 ("PUT", f"/api/v1/namespaces/{NS}/configmaps/{name}", dict(cm, data={"k": "w" * 200})),
                 ("DELETE", f"/api/v1/namespaces/{NS}/configmaps/{name}", None)]
        for m, p, b in steps:
            if time.time() >= t_end: break
            call(c, m, p, b)
            nxt += per_worker_interval
            time.sleep(max(0, nxt - time.time()))

def watcher():
    while time.time() < t_end:
        try:
            c = conn(); c.request("GET", f"/api/v1/namespaces/{NS}/configmaps?watch=true&timeoutSeconds=20"); r = c.getresponse()
            end = time.time() + 20
            while time.time() < min(end, t_end):
                if not r.read1(4096): break
            c.close()
        except Exception as e:
            with lock: errs["watch-" + type(e).__name__] = errs.get("watch-" + type(e).__name__, 0) + 1
            time.sleep(1)

ts = [threading.Thread(target=worker, args=(i,)) for i in range(workers)] + [threading.Thread(target=watcher)]
t0 = time.time()
for t in ts: t.start()
for t in ts: t.join()
el = time.time() - t0
lat.sort()
def pct(p): return round(lat[min(len(lat) - 1, int(len(lat) * p))], 1) if lat else None
print(json.dumps({"total": total[0], "errors": sum(errs.values()), "error_kinds": errs, "seconds": round(el, 1),
                  "achieved_rps": round(total[0] / el, 1), "p50_ms": pct(0.50), "p95_ms": pct(0.95), "p99_ms": pct(0.99)}))
