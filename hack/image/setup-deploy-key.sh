#!/usr/bin/env bash
# One-time setup: give the cluster's image-build job READ-ONLY access to this private repository.
#
# What it does:
#   1. generates an ed25519 key pair in a temporary directory
#   2. registers the public half on the repository as a read-only deploy key (Forgejo API; uses the
#      token in ~/.config/arcology/forgejo-token, passed to curl on stdin, not on the command line)
#   3. stores the private half, plus the server's SSH host key, as a Secret in namespace
#      arcology-build on the lab cluster
#   4. discards the local copy of the private key
#
# The key can read this one repository and nothing else. To rotate it, delete the deploy key in the
# repository settings and run this script again.
set -euo pipefail

FORGEJO_URL="${FORGEJO_URL:-http://lab-host.example.ts.net:3030}"
TAILNET_HOST="${TAILNET_HOST:-lab-host.example.ts.net}"
LAN_HOST="${LAN_HOST:-192.0.2.2}"   # how cluster nodes reach Forgejo's SSH port
SSH_PORT="${SSH_PORT:-2222}"
REPO="${REPO:-skeptomai/arcology}"
TOKEN_FILE="${FORGEJO_TOKEN_FILE:-${HOME}/.config/arcology/forgejo-token}"
NS="arcology-build"

[[ -r "${TOKEN_FILE}" ]] || { echo "Cannot read ${TOKEN_FILE}" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf -- "${TMP}"' EXIT

ssh-keygen -t ed25519 -N "" -C "arcology-image-build" -f "${TMP}/id_ed25519" -q

# the workstation reaches Forgejo's SSH port over the tailnet; the cluster reaches it on the LAN address. It is
# the same server, so reuse its host key under the LAN address.
ssh-keyscan -p "${SSH_PORT}" "${TAILNET_HOST}" 2>/dev/null \
  | sed "s/^\[${TAILNET_HOST}\]:${SSH_PORT}/[${LAN_HOST}]:${SSH_PORT}/" > "${TMP}/known_hosts"
[[ -s "${TMP}/known_hosts" ]] || { echo "Could not read the server's SSH host key" >&2; exit 1; }

PUB="$(cat "${TMP}/id_ed25519.pub")"
BODY="$(printf '{"title":"arcology-image-build","key":"%s","read_only":true}' "${PUB}")"
STATUS="$(printf 'header = "Authorization: token %s"\n' "$(cat "${TOKEN_FILE}")" \
  | curl -sS -K - -o "${TMP}/response.json" -w '%{http_code}' -X POST \
      -H 'Content-Type: application/json' -d "${BODY}" \
      "${FORGEJO_URL}/api/v1/repos/${REPO}/keys")"
if [[ "${STATUS}" != "201" ]]; then
  echo "Registering the deploy key failed (HTTP ${STATUS}): $(head -c 200 "${TMP}/response.json")" >&2
  echo "If a key named arcology-image-build already exists, delete it in the repository settings first." >&2
  exit 1
fi
echo "Registered read-only deploy key on ${REPO}"

kubectl create namespace "${NS}" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "${NS}" create secret generic arcology-build-deploy-key \
  --from-file=id_ed25519="${TMP}/id_ed25519" \
  --from-file=known_hosts="${TMP}/known_hosts" \
  --dry-run=client -o yaml | kubectl apply -f -
echo "Stored the private key as secret/arcology-build-deploy-key in namespace ${NS}"
