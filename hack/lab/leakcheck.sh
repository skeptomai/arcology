#!/usr/bin/env bash
# M15 security check: no secret material in controller logs, Events or CR status. Read-only.
# For one tenant (default cs-plain in arcology-coldstart) it takes the ACTUAL secret values (private-key bodies, tokens, kubeconfig credential fields; public
# certificates are skipped) and fails if any appears, as text or as base64, in: the logs of every controller pod (current and previous), every Event message in the
# cluster, and the YAML of every VirtualizedControlPlane, VirtualizedControlPlaneDatastore and Cluster object. It prints counts only, never a secret value.
# Usage: [NS=arcology-coldstart TENANT=cs-plain] hack/lab/leakcheck.sh
set -uo pipefail
NS="${NS:-arcology-coldstart}"; TENANT="${TENANT:-cs-plain}"; SYS="${SYS:-arcology-system}"
python3 -I - "$NS" "$TENANT" "$SYS" <<'PY'
import base64, json, re, subprocess, sys
ns, tenant, sysns = sys.argv[1:4]
def k(*a):
    r = subprocess.run(["kubectl", "--request-timeout=60s", *a], capture_output=True, text=True); return r.stdout
secrets = json.loads(k("-n", ns, "get", "secrets", "-o", "json"))["items"]
needles = {}  # label -> list of strings (text forms)
def add(label, s):
    s = s.strip()
    if len(s) >= 16: needles.setdefault(label, set()).add(s)
for s in secrets:
    name = s["metadata"]["name"]
    if not name.startswith(tenant + "-"): continue
    for key, v in (s.get("data") or {}).items():
        try: txt = base64.b64decode(v).decode("utf-8", "replace")
        except Exception: continue
        label = f"{name}/{key}"
        if name.endswith("-join-token") and key != "token-secret": continue   # token-id, expiration, usages and groups are not secret
        if "BEGIN CERTIFICATE" in txt and "PRIVATE KEY" not in txt: continue   # public
        if "PRIVATE KEY" in txt:
            for m in re.finditer(r"-----BEGIN [A-Z ]*PRIVATE KEY-----(.*?)-----END", txt, re.S):
                body = "".join(m.group(1).split()); add(label, body[40:120])      # a slice from the middle of the key body
        elif "apiVersion" in txt and "users:" in txt:                             # kubeconfig: take its credential fields
            for m in re.finditer(r"(client-key-data|token):\s*(\S+)", txt): add(label, m.group(2)[:120])
        else:
            add(label, txt[:200])
print(f"tenant {tenant}: {sum(len(v) for v in needles.values())} secret values from {len(needles)} secret fields checked as text and base64")
hay = {}
pods = [l.split("/")[1] for l in k("-n", sysns, "get", "pods", "-o", "name").split()]
for p in pods:
    hay[f"log {p}"] = k("-n", sysns, "logs", p, "--tail=-1") + k("-n", sysns, "logs", p, "--previous", "--tail=-1")
ev = json.loads(k("get", "events", "-A", "-o", "json"))["items"]
hay["events"] = "\n".join(e.get("message", "") + " " + e.get("note", "") for e in ev)
for kind in ("virtualizedcontrolplanes", "virtualizedcontrolplanedatastores", "clusters.cluster.x-k8s.io"):
    hay[f"objects {kind}"] = k("get", kind, "-A", "-o", "yaml")
bad = 0
for where, text in hay.items():
    n = 0
    for label, vals in needles.items():
        for v in vals:
            for form in (v, base64.b64encode(v.encode()).decode()):
                if form in text: n += 1; print(f"  LEAK in {where}: value of {label}"); break
    print(f"{where}: {len(text)} bytes scanned, {n} leaks"); bad += n
print(f"== summary: {'0 leaks' if not bad else str(bad) + ' LEAKS'}"); sys.exit(1 if bad else 0)
PY
