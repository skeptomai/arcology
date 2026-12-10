#!/usr/bin/env bash
# L7 root-material restore drill (milestone M13, runbook docs/runbooks/root-material-backup.md). Two disposable Plain tenants on the lab pool in
# namespace arcology-drill-rm: rm-a is restored from OpenBao, rm-b is the control that is deliberately NOT restored.
#   R1  each tenant's root Secrets (-ca, -proxy, -sa) are marked exported and the copy in OpenBao equals the Secret (certificate hash)
#   R2  both control planes are paused and their root Secrets AND the API server's serving certificate deleted (the loss); all are really gone
#   R3  rm-a is restored with hack/openbao/restore-root-material.sh; its CA certificate hash equals the original
#   R4  both are unpaused. rm-a: the controller issues a NEW serving certificate from the restored CA, the API server serves it, and the ORIGINAL CA
#       and admin credentials (a copy taken before the loss) still validate it and authenticate: this is the continuity a worker depends on. rm-b (control): the controller minted a NEW CA, and the original
#       credentials are rejected: so the check does discriminate, and this is what losing the root material costs.
# Usage: hack/lab/rootmaterial.sh      Needs the manager deployed with the OpenBao overlay (config/lab-openbao) and ~/.config/arcology/openbao-token.
set -uo pipefail
cd "$(dirname "$0")"; mkdir -p results
NS=arcology-drill-rm; POOL=lab-pool; VERSION="${VERSION:-v1.35.5}"
LOG="results/rootmaterial-$(date +%Y%m%d-%H%M%S).txt"; PASS=0; FAIL=0
TOKFILE="${OPENBAO_TOKEN_FILE:-$HOME/.config/arcology/openbao-token}"
WORK=$(mktemp -d); chmod 700 "$WORK"
say() { echo "$*" | tee -a "$LOG"; }
ok() { say "PASS  $1"; PASS=$((PASS+1)); }
bad() { say "FAIL  $1${2:+  ($2)}"; FAIL=$((FAIL+1)); }
ctl() { kubectl --request-timeout=30s "$@"; }
wait_for() { local limit="$1"; shift; local s; s=$(date +%s); while [ $(( $(date +%s) - s )) -lt "$limit" ]; do "$@" >/dev/null 2>&1 && { echo $(( $(date +%s) - s )); return 0; }; sleep 2; done; echo "$limit+"; return 1; }
vready() { [ "$(ctl -n $NS get vcp $1 -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = True ]; }
sec_hash() { ctl -n $NS get secret "$1" -o jsonpath='{.data.tls\.crt}' 2>/dev/null | base64 -d 2>/dev/null | sha256sum | cut -c1-16; }
key_hash() { ctl -n $NS get secret "$1" -o jsonpath='{.data.tls\.key}' 2>/dev/null | base64 -d 2>/dev/null | sha256sum | cut -c1-16; }
bao_hash() { # certificate hash of the OpenBao copy of a Secret
  kubectl -n openbao exec -i openbao-0 -- env BAO_TOKEN="$(cat "$TOKFILE")" bao kv get -format=json -mount=arcology "$NS/$1/$2" 2>/dev/null \
    | python3 -c 'import hashlib,json,sys; print(hashlib.sha256(bytes.fromhex(json.load(sys.stdin)["data"]["data"]["tls.crt"])).hexdigest()[:16])' 2>/dev/null; }
tc() { ctl -n $NS exec lab-orig-$1 -- python /s/tenant_client.py "$1-apiserver.$NS.svc" "${@:2}"; }
der_secret() { ctl -n $NS get secret "$1" -o jsonpath='{.data.tls\.crt}' 2>/dev/null | base64 -d 2>/dev/null | openssl x509 -outform der 2>/dev/null | sha256sum | cut -c1-16; }
der_served() { ctl -n $NS exec lab-orig-$1 -- python -c "import ssl,hashlib,sys; print(hashlib.sha256(ssl.PEM_cert_to_DER_cert(ssl.get_server_certificate(('$1-apiserver.$NS.svc',6443)))).hexdigest()[:16])" 2>/dev/null; }
serving_new() { [ -n "$(der_secret $1-apiserver)" ] && [ "$(der_served $1)" = "$(der_secret $1-apiserver)" ]; }
cleanup() { ctl -n $NS delete vcp --all --wait=true --timeout=300s >/dev/null 2>&1; ctl delete ns $NS --wait=true --timeout=300s >/dev/null 2>&1; rm -rf "$WORK"; }
orig_pod() { # a pod holding a COPY of the tenant's CA and admin credentials, taken before the loss
  local cp="$1" pod="lab-orig-$1"
  ctl -n $NS get secret $cp-ca -o jsonpath='{.data.tls\.crt}' | base64 -d > "$WORK/$cp-ca.crt"
  ctl -n $NS get secret $cp-admin -o jsonpath='{.data.tls\.crt}' | base64 -d > "$WORK/$cp-admin.crt"
  ctl -n $NS get secret $cp-admin -o jsonpath='{.data.tls\.key}' | base64 -d > "$WORK/$cp-admin.key"
  ctl -n $NS create secret generic orig-$cp --from-file=ca.crt="$WORK/$cp-ca.crt" --from-file=tls.crt="$WORK/$cp-admin.crt" --from-file=tls.key="$WORK/$cp-admin.key" >/dev/null
  ctl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: $pod, namespace: $NS}
spec:
  containers:
    - name: c
      image: python:3.12-alpine
      command: [sleep, "7200"]
      volumeMounts: [{name: creds, mountPath: /creds}, {name: s, mountPath: /s}]
  volumes:
    - {name: creds, secret: {secretName: orig-$cp}}
    - {name: s, configMap: {name: lab-scripts}}
YAML
  ctl -n $NS wait --for=condition=Ready pod/$pod --timeout=180s >/dev/null
}

say "L7 root-material restore drill, $(date -Is)"
[ -s "$TOKFILE" ] || { say "no OpenBao token at $TOKFILE"; exit 1; }
ctl create ns $NS --dry-run=client -o yaml | ctl apply -f - >/dev/null
ctl -n $NS create configmap lab-scripts --from-file=prober.py --from-file=tenant_client.py --dry-run=client -o yaml | ctl apply -f - >/dev/null
for t in rm-a rm-b; do ctl apply -f - >/dev/null <<YAML
apiVersion: arcology.skeptomai.com/v1alpha1
kind: VirtualizedControlPlane
metadata: {name: $t, namespace: $NS}
spec:
  version: $VERSION
  replicas: 1
  virtualization: {backend: Plain, plain: {nodeSelector: {node-class: performance}}}
  dataStoreRef: {name: $POOL, deletePolicy: Delete}
  network: {podCIDR: 10.244.0.0/16, serviceCIDR: 10.96.0.0/12, serviceType: ClusterIP}
YAML
done
for t in rm-a rm-b; do tt=$(wait_for 300 vready $t) && ok "$t Ready in ${tt}s" || { bad "$t Ready"; cleanup; exit 1; }; done

# R1 exported, and the copy equals the Secret
declare -A ORIG_CA ORIG_SA ORIG_PROXY ORIG_API
for t in rm-a rm-b; do
  exported() { [ "$(ctl -n $NS get secret $t-$1 -o jsonpath='{.metadata.annotations.arcology\.skeptomai\.com/root-material-exported}' 2>/dev/null)" != "" ]; }
  all=1; for s in ca proxy sa; do exported "$s" || { for _ in $(seq 1 60); do exported "$s" && break; sleep 2; done; exported "$s" || all=0; }; done
  [ $all = 1 ] && ok "R1 $t: -ca, -proxy and -sa are marked exported" || { bad "R1 $t exported"; cleanup; exit 1; }
  for s in ca proxy sa; do
    a=$(sec_hash $t-$s); b=$(bao_hash $t $t-$s)
    [ -n "$a" ] && [ "$a" = "$b" ] && ok "R1 $t-$s: the OpenBao copy equals the Secret (cert $a)" || bad "R1 $t-$s: OpenBao copy" "secret=$a openbao=$b"
  done
  ORIG_CA[$t]=$(sec_hash $t-ca); ORIG_PROXY[$t]=$(sec_hash $t-proxy); ORIG_SA[$t]=$(key_hash $t-sa); ORIG_API[$t]=$(der_secret $t-apiserver)
  orig_pod $t || { bad "$t original-credentials pod"; cleanup; exit 1; }
  tc $t readyz >/dev/null 2>&1 && ok "R1 $t: the original credentials authenticate (baseline)" || bad "R1 $t baseline" "$(tc $t readyz 2>&1 | tail -1)"
done

# R2 the loss
for t in rm-a rm-b; do ctl -n $NS annotate vcp $t cluster.x-k8s.io/paused=true --overwrite >/dev/null; done
sleep 5
for t in rm-a rm-b; do for s in ca proxy sa apiserver; do ctl -n $NS delete secret $t-$s --wait=true >/dev/null 2>&1; done; done
left=0; for t in rm-a rm-b; do for s in ca proxy sa apiserver; do ctl -n $NS get secret $t-$s >/dev/null 2>&1 && left=$((left+1)); done; done
[ $left = 0 ] && ok "R2 both control planes paused; the CA, front-proxy CA, service-account and API server serving Secrets of both are deleted (the loss)" || bad "R2 root Secrets deleted" "$left remain"

# R3 restore rm-a only
out=$(../openbao/restore-root-material.sh $NS rm-a 2>&1); say "     $(echo "$out" | tr '\n' ' ')"
n=$(echo "$out" | grep -c '^RESTORED'); [ "$n" = 3 ] && ok "R3 rm-a: three root Secrets restored from OpenBao" || bad "R3 restore" "$out"
[ "$(sec_hash rm-a-ca)" = "${ORIG_CA[rm-a]}" ] && ok "R3 rm-a-ca certificate equals the original (${ORIG_CA[rm-a]})" || bad "R3 rm-a-ca certificate" "now $(sec_hash rm-a-ca) original ${ORIG_CA[rm-a]}"
[ "$(sec_hash rm-a-proxy)" = "${ORIG_PROXY[rm-a]}" ] && [ "$(key_hash rm-a-sa)" = "${ORIG_SA[rm-a]}" ] && ok "R3 rm-a-proxy certificate and rm-a-sa key equal the originals" || bad "R3 proxy/sa equal the originals"

# R4 unpause both
S0=$(date +%s)
for t in rm-a rm-b; do ctl -n $NS annotate vcp $t cluster.x-k8s.io/paused- >/dev/null; done
t=$(wait_for 400 vready rm-a) && ok "R4 rm-a Ready again ${t}s after unpausing" || bad "R4 rm-a Ready again" "$(ctl -n $NS get vcp rm-a -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}')"
[ "$(sec_hash rm-a-ca)" = "${ORIG_CA[rm-a]}" ] && [ "$(key_hash rm-a-sa)" = "${ORIG_SA[rm-a]}" ] && ok "R4 rm-a kept its restored CA and service-account key (the controller adopted them)" || bad "R4 rm-a kept the CA" "ca now $(sec_hash rm-a-ca) original ${ORIG_CA[rm-a]}"
t=$(wait_for 120 serving_new rm-a) && ok "R4 rm-a: a NEW serving certificate was issued from the restored CA ($(der_secret rm-a-apiserver), was ${ORIG_API[rm-a]}) and the API server serves it (${t}s)" || bad "R4 rm-a new serving certificate served" "secret=$(der_secret rm-a-apiserver) served=$(der_served rm-a)"
[ -n "$(der_secret rm-a-apiserver)" ] && [ "$(der_secret rm-a-apiserver)" != "${ORIG_API[rm-a]}" ] || bad "R4 rm-a serving certificate was really reissued"
tc rm-a readyz >/dev/null 2>&1 && ok "R4 rm-a: the ORIGINAL CA validates the reissued serving certificate and the ORIGINAL admin credentials authenticate" || bad "R4 rm-a original credentials" "$(tc rm-a readyz 2>&1 | tail -1)"
t=$(wait_for 400 vready rm-b) && ok "R4 control rm-b Ready again (new root material) in ${t}s" || bad "R4 control rm-b Ready"
[ "$(sec_hash rm-b-ca)" != "${ORIG_CA[rm-b]}" ] && [ -n "$(sec_hash rm-b-ca)" ] && ok "R4 control rm-b: the controller minted a NEW CA (${ORIG_CA[rm-b]} -> $(sec_hash rm-b-ca))" || bad "R4 control rm-b new CA"
wait_for 120 serving_new rm-b >/dev/null
tc rm-b readyz >/dev/null 2>&1 && bad "R4 control rm-b: the original credentials were still accepted (the check cannot tell restored from lost)" || ok "R4 control rm-b: the ORIGINAL credentials are rejected without a restore (this is what losing the root material costs)"
say "     recovery took $(( $(date +%s) - S0 ))s from unpausing to both tenants checked"
cleanup
say; say "== summary: $PASS passed, $FAIL failed (log: $LOG)"; [ "$FAIL" -eq 0 ]
