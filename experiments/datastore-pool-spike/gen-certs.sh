#!/usr/bin/env bash
# Generate the spike's PKI locally (nothing touches the cluster):
#   ca.crt/ca.key        pool CA
#   server.crt/.key      serves clients AND peers (SANs cover the headless service)
#   root.crt/.key        client cert, CN=root (etcd's built-in admin user)
#   tenant-<i>.crt/.key  client certs, CN=tenant-<i> (mapped to etcd users in the spike)
# Why client certificates: kube-apiserver authenticates to etcd only with a client
# certificate (--etcd-certfile/--etcd-keyfile), not a password, so per-tenant isolation in a
# shared etcd has to be certificate CN -> etcd user -> role limited to a key prefix.
# Usage: gen-certs.sh <output-dir> [tenant-count]
set -euo pipefail
OUT="${1:?usage: gen-certs.sh <output-dir> [tenant-count]}"
N="${2:-3}"
NS=spike-dspool
SVC=etcd-pool
mkdir -p "$OUT"
cd "$OUT"

openssl ecparam -name prime256v1 -genkey -noout -out ca.key
openssl req -x509 -new -key ca.key -sha256 -days 30 -subj "/CN=spike-etcd-ca" -out ca.crt

issue() { # issue <name> <subject CN> <extfile contents>
  local name="$1" cn="$2" ext="$3"
  openssl ecparam -name prime256v1 -genkey -noout -out "$name.key"
  openssl req -new -key "$name.key" -subj "/CN=$cn" -out "$name.csr"
  printf '%s\n' "$ext" > "$name.ext"
  openssl x509 -req -in "$name.csr" -CA ca.crt -CAkey ca.key -CAcreateserial \
    -days 30 -sha256 -extfile "$name.ext" -out "$name.crt" 2>/dev/null
  rm -f "$name.csr" "$name.ext"
}

issue server "etcd-pool" "subjectAltName=DNS:*.${SVC}.${NS}.svc,DNS:${SVC}.${NS}.svc,DNS:localhost,IP:127.0.0.1
extendedKeyUsage=serverAuth,clientAuth"
issue root "root" "extendedKeyUsage=clientAuth"
for i in $(seq 1 "$N"); do
  issue "tenant-$i" "tenant-$i" "extendedKeyUsage=clientAuth"
done
echo "Wrote CA, server, root and $N tenant certificates to $OUT"
