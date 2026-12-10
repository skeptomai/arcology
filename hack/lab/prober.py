"""Continuous availability prober for the lab lifecycle suite. Usage: prober.py HOST SECONDS
Sends GET /readyz through the tenant's Service every 100 ms with a 1 s timeout for SECONDS, then prints one
JSON summary line: total requests, failed requests, the longest run of failures (seconds), first/last failure offsets."""
import http.client, json, ssl, sys, time

host, dur = sys.argv[1], float(sys.argv[2])
ctx = ssl.create_default_context(cafile="/creds/ca.crt")
ctx.load_cert_chain("/creds/tls.crt", "/creds/tls.key")
t0 = time.time(); total = failed = 0; run_start = None; longest = 0.0; first = last = None; errs = {}
while time.time() - t0 < dur:
    t = time.time()
    try:
        c = http.client.HTTPSConnection(host, 6443, context=ctx, timeout=1.0)
        c.request("GET", "/readyz"); r = c.getresponse(); r.read(); ok = r.status == 200
        if not ok:
            errs[str(r.status)] = errs.get(str(r.status), 0) + 1
    except Exception as e:
        ok = False; k = type(e).__name__; errs[k] = errs.get(k, 0) + 1
    total += 1
    if ok:
        if run_start is not None:
            longest = max(longest, t - run_start); run_start = None
    else:
        failed += 1; first = first if first is not None else round(t - t0, 1); last = round(t - t0, 1)
        run_start = run_start if run_start is not None else t
    time.sleep(max(0, 0.1 - (time.time() - t)))
if run_start is not None:
    longest = max(longest, time.time() - run_start)
print(json.dumps({"total": total, "failed": failed, "longest_failure_s": round(longest, 2), "first_failure_at_s": first,
                  "last_failure_at_s": last, "errors": errs}))
