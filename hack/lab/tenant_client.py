"""Tiny tenant API client for the lab suite, run inside the cluster (no kubectl port-forward needed).
Usage: tenant_client.py HOST CMD [args]. Credentials come from /creds (admin certificate and the CA).
Commands: get PATH | tokencheck TOKEN | clusterinfo | readyz | mkns NAME | delns NAME | getns NAME | mkcm NS NAME KEY VALUE | getcm NS NAME | delcm NS NAME | cmnames NS
"""
import http.client, json, ssl, sys

host, cmd, args = sys.argv[1], sys.argv[2], sys.argv[3:]
ctx = ssl.create_default_context(cafile="/creds/ca.crt")
ctx.load_cert_chain("/creds/tls.crt", "/creds/tls.key")

def call(method, path, body=None):
    c = http.client.HTTPSConnection(host, 6443, context=ctx, timeout=10)
    c.request(method, path, json.dumps(body) if body is not None else None, {"Content-Type": "application/json"})
    r = c.getresponse()
    data = r.read().decode()
    return r.status, data

if cmd == "get":
    s, d = call("GET", args[0])
    print(s); sys.exit(0 if s == 200 else 1)
elif cmd == "tokencheck":
    # Authenticate with a bootstrap token only (no client certificate): the tenant must say Forbidden, naming the bootstrap user.
    c0 = ssl.create_default_context(cafile="/creds/ca.crt")
    c = http.client.HTTPSConnection(host, 6443, context=c0, timeout=10)
    c.request("GET", "/api/v1/namespaces", headers={"Authorization": "Bearer " + args[0]})
    r = c.getresponse(); d = r.read().decode()
    ok = r.status == 403 and "system:bootstrap:" in d
    print(r.status, "named the bootstrap user" if ok else d[:120]); sys.exit(0 if ok else 1)
elif cmd == "clusterinfo":
    c0 = ssl.create_default_context(cafile="/creds/ca.crt")
    c = http.client.HTTPSConnection(host, 6443, context=c0, timeout=10)
    c.request("GET", "/api/v1/namespaces/kube-public/configmaps/cluster-info")
    r = c.getresponse(); d = r.read().decode()
    print(" ".join(sorted(json.loads(d).get("data", {}))) if r.status == 200 else r.status); sys.exit(0 if r.status == 200 else 1)
elif cmd == "readyz":
    s, d = call("GET", "/readyz")
    print(s, d); sys.exit(0 if s == 200 else 1)
elif cmd == "mkns":
    s, d = call("POST", "/api/v1/namespaces", {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": args[0]}})
    print(s); sys.exit(0 if s in (200, 201, 409) else 1)
elif cmd == "delns":
    s, d = call("DELETE", "/api/v1/namespaces/" + args[0])
    print(s); sys.exit(0 if s in (200, 202, 404) else 1)
elif cmd == "getns":
    s, d = call("GET", "/api/v1/namespaces/" + args[0])
    print(s); sys.exit(0 if s == 200 else 1)
elif cmd == "mkcm":
    ns, name, k, v = args
    s, d = call("POST", f"/api/v1/namespaces/{ns}/configmaps", {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": name}, "data": {k: v}})
    print(s); sys.exit(0 if s in (200, 201) else 1)
elif cmd == "getcm":
    s, d = call("GET", f"/api/v1/namespaces/{args[0]}/configmaps/{args[1]}")
    if s == 200:
        print(json.dumps(json.loads(d).get("data")))
    else:
        print(s)
    sys.exit(0 if s == 200 else 3 if s == 404 else 1)
elif cmd == "delcm":
    s, d = call("DELETE", f"/api/v1/namespaces/{args[0]}/configmaps/{args[1]}")
    print(s); sys.exit(0 if s in (200, 202) else 1)
elif cmd == "cmnames":
    s, d = call("GET", f"/api/v1/namespaces/{args[0]}/configmaps")
    print(" ".join(sorted(i["metadata"]["name"] for i in json.loads(d)["items"]))); sys.exit(0 if s == 200 else 1)
else:
    sys.exit(2)
