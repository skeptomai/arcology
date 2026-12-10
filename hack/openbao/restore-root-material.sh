#!/usr/bin/env bash
# Restore the root material of one control plane from OpenBao (runbook docs/runbooks/root-material-backup.md, drilled by hack/lab/rootmaterial.sh).
# It recreates <control plane>-ca, -proxy and -sa in the tenant's namespace with the type, labels and data the controller expects, reading the
# copies the controller's export hook wrote to arcology/<namespace>/<control plane>/<secret>. The controller then adopts them on its next
# reconcile (it keeps a CA that exists and reissues only the leaf certificates).
#
# Safety: it never overwrites a Secret that exists (set FORCE=1 to replace one). Run it while the control plane is paused
# (kubectl annotate vcp <name> cluster.x-k8s.io/paused=true), otherwise the controller mints a NEW CA the moment the old one is gone,
# and a new CA strands every worker. Remove the annotation after the restore.
#
# Usage: hack/openbao/restore-root-material.sh <namespace> <control plane> [suffix...]     (default suffixes: ca proxy sa)
# Reads the scoped token from $OPENBAO_TOKEN_FILE (default ~/.config/arcology/openbao-token: it may read under arcology/). No secret is printed.
set -euo pipefail
[ $# -ge 2 ] || { sed -n 2,16p "$0" >&2; exit 2; }
NS=$1; CP=$2; shift 2
SUFFIXES=("$@"); [ ${#SUFFIXES[@]} -gt 0 ] || SUFFIXES=(ca proxy sa)
TOKFILE=${OPENBAO_TOKEN_FILE:-$HOME/.config/arcology/openbao-token}; MOUNT=${OPENBAO_MOUNT:-arcology}
[ -s "$TOKFILE" ] || { echo "no OpenBao token in $TOKFILE" >&2; exit 1; }
for s in "${SUFFIXES[@]}"; do
  name="$CP-$s"
  if kubectl -n "$NS" get secret "$name" >/dev/null 2>&1 && [ "${FORCE:-}" != 1 ]; then
    echo "SKIP  $NS/$name exists (FORCE=1 to replace it)"; continue
  fi
  JSON=$(kubectl -n openbao exec -i openbao-0 -- env BAO_TOKEN="$(cat "$TOKFILE")" bao kv get -format=json -mount="$MOUNT" "$NS/$CP/$name")
  printf '%s' "$JSON" | python3 -c '
import base64, json, sys
ns, cp, name = sys.argv[1:4]
d = json.load(sys.stdin)["data"]["data"]
assert d["namespace"] == ns and d["controlPlane"] == cp and d["secretName"] == name, "backup is for " + str(d.get("namespace")) + "/" + str(d.get("controlPlane"))
data = {k: base64.b64encode(bytes.fromhex(d[k])).decode() for k in ("tls.crt", "tls.key")}  # the exporter stores hex
print(json.dumps({"apiVersion": "v1", "kind": "Secret", "type": "cluster.x-k8s.io/secret",
  "metadata": {"name": name, "namespace": ns, "labels": {"cluster.x-k8s.io/cluster-name": cp, "app.kubernetes.io/managed-by": "arcology"}},
  "data": data}))' "$NS" "$CP" "$name" | kubectl apply -f - >/dev/null
  echo "RESTORED  $NS/$name"
done
