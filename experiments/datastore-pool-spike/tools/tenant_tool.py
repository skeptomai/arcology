#!/usr/bin/env python3
"""Helper for the per-tenant backup and restore drill. Python standard library only.

Runs inside the cluster (the "toolbox" pod), where it can reach the tenant apiservers and the etcd pool.

  seed <tenant> <count>        create <count> ConfigMaps (1 KB each) in namespace "bk" through the tenant API
  digest <tenant>              print count and a SHA-256 over the sorted names and contents of those ConfigMaps
  disaster <tenant>            delete every ConfigMap in "bk" (what an accidental deletion looks like)
  etcd-dump <tenant> <file>    consistent dump of ONLY this tenant's key range from the shared etcd pool
  etcd-restore <tenant> <file> replace this tenant's key range with the dump (the tenant apiserver must be stopped)

etcd access uses the pool's JSON gateway with the admin client certificate mounted at /certs.
"""
import base64
import hashlib
import json
import os
import ssl
import sys
import time
import urllib.error
import urllib.request

NS = "spike-dspool"
ETCD = "https://etcd-0.etcd-pool.%s.svc:2379" % NS


def b64(b):
    return base64.b64encode(b).decode()


def unb64(s):
    return base64.b64decode(s)


def etcd_call(path, body):
    ctx = ssl.create_default_context(cafile="/certs/ca.crt")
    ctx.load_cert_chain("/certs/root.crt", "/certs/root.key")
    req = urllib.request.Request(ETCD + path, data=json.dumps(body).encode(), headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, context=ctx, timeout=60) as r:
        return json.loads(r.read())


def prefix_range(prefix):
    key = prefix.encode()
    end = bytearray(key)
    end[-1] += 1  # the smallest key greater than every key with this prefix
    return key, bytes(end)


def tenant_prefix(tenant):
    return "/tenant-%s/" % tenant


def kube(tenant, method, path, body=None, ns=None):
    ns = ns or os.environ.get("TENANT_NS", "spike-dspool")
    token = open("/auth/token").read().strip()
    ctx = ssl.create_default_context()
    ctx.check_hostname = False
    ctx.verify_mode = ssl.CERT_NONE
    url = "https://tenant-%s.%s.svc:6443%s" % (tenant, ns, path)
    req = urllib.request.Request(url, method=method, data=None if body is None else json.dumps(body).encode(),
                                 headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
    # A Deployment reports Available slightly before its Service routes to the new pod, so retry
    # connection-level failures (not HTTP errors) for a while.
    last = None
    for _ in range(40):
        try:
            with urllib.request.urlopen(req, context=ctx, timeout=60) as r:
                data = r.read()
                return r.status, (json.loads(data) if data else None)
        except urllib.error.HTTPError:
            raise
        except urllib.error.URLError as e:
            last = e
            time.sleep(2)
    raise last


def cmd_seed(tenant, count):
    try:
        kube(tenant, "POST", "/api/v1/namespaces", {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": "bk"}})
    except urllib.error.HTTPError as e:
        if e.code != 409:
            raise
    created = 0
    for i in range(count):
        try:
            kube(tenant, "POST", "/api/v1/namespaces/bk/configmaps", {
                "apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "item-%04d" % i},
                "data": {"payload": hashlib.sha256(str(i).encode()).hexdigest() * 16}})
            created += 1
        except urllib.error.HTTPError as e:
            if e.code != 409:  # already seeded by an earlier run: fine, seeding is idempotent
                raise
    print("seeded tenant %s: %d ConfigMaps created, %d already present" % (tenant, created, count - created))


def digest(tenant):
    _, lst = kube(tenant, "GET", "/api/v1/namespaces/bk/configmaps")
    items = sorted(lst["items"], key=lambda o: o["metadata"]["name"])
    h = hashlib.sha256()
    for o in items:
        h.update(o["metadata"]["name"].encode())
        h.update(json.dumps(o.get("data", {}), sort_keys=True).encode())
    return len(items), h.hexdigest()[:16]


def cmd_digest(tenant):
    n, d = digest(tenant)
    print("tenant %s: %d ConfigMaps, content digest %s" % (tenant, n, d))


def cmd_disaster(tenant):
    kube(tenant, "DELETE", "/api/v1/namespaces/bk/configmaps")
    print("deleted all ConfigMaps in namespace bk for tenant %s" % tenant)


def cmd_dump(tenant, path):
    start = time.time()
    key, end = prefix_range(tenant_prefix(tenant))
    rev = None
    out = []
    cursor = key
    while True:
        body = {"key": b64(cursor), "range_end": b64(end), "limit": "500"}
        if rev:
            body["revision"] = rev  # every page at the same revision: a consistent snapshot of the range
        resp = etcd_call("/v3/kv/range", body)
        rev = rev or resp["header"]["revision"]
        kvs = resp.get("kvs", [])
        out += [{"k": kv["key"], "v": kv.get("value", "")} for kv in kvs]
        if not resp.get("more") or not kvs:
            break
        cursor = unb64(kvs[-1]["key"]) + b"\x00"
    json.dump({"tenant": tenant, "revision": rev, "keys": out}, open(path, "w"))
    size = sum(len(x["k"]) + len(x["v"]) for x in out) * 3 // 4
    print("dumped %d keys (%.1f KB) of tenant %s at revision %s in %.2f s" % (len(out), size / 1024, tenant, rev, time.time() - start))


def cmd_restore(tenant, path):
    start = time.time()
    data = json.load(open(path))
    assert data["tenant"] == tenant, "dump belongs to another tenant"
    key, end = prefix_range(tenant_prefix(tenant))
    deleted = etcd_call("/v3/kv/deleterange", {"key": b64(key), "range_end": b64(end)})
    keys = data["keys"]
    for i in range(0, len(keys), 100):  # the pool allows 128 operations per transaction
        ops = [{"request_put": {"key": kv["k"], "value": kv["v"]}} for kv in keys[i:i + 100]]
        etcd_call("/v3/kv/txn", {"success": ops})
    print("replaced tenant %s range: deleted %s keys, restored %d keys in %.2f s" % (
        tenant, deleted.get("deleted", "0"), len(keys), time.time() - start))


if __name__ == "__main__":
    c = sys.argv[1]
    a = sys.argv[2:]
    {"seed": lambda: cmd_seed(a[0], int(a[1])), "digest": lambda: cmd_digest(a[0]), "disaster": lambda: cmd_disaster(a[0]),
     "etcd-dump": lambda: cmd_dump(a[0], a[1]), "etcd-restore": lambda: cmd_restore(a[0], a[1])}[c]()
