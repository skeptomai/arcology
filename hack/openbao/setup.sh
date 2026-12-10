#!/usr/bin/env bash
# One-time OpenBao setup for the root-material backup (milestone M13). Run it yourself, as OpenBao's owner:
#   hack/openbao/setup.sh
# It asks for an admin token (hidden, never written to disk or shown), then in the in-cluster OpenBao (namespace openbao, pod openbao-0):
#   1. enables a kv-v2 mount at arcology/ (skipped if it exists)
#   2. writes the policy arcology-root-material: create, read, update, list under arcology/ ONLY. No delete, no other path.
#   3. creates a periodic orphan token with that policy (1 year, renewable) and saves it to ~/.config/arcology/openbao-token (mode 600),
#      the same way the Forgejo token is kept. The token is printed nowhere.
# The controller later gets the token as a Secret in arcology-system; it can write backups of the CA and service-account keys, nothing else.
# NOTE: this OpenBao runs in the same cluster as the controller. A backup in it survives a controller or tenant mistake but NOT the loss of
# the whole cluster. See docs/runbooks/root-material-backup.md for the choice and the lab-host alternative.
set -euo pipefail
OUT="$HOME/.config/arcology/openbao-token"; mkdir -p "$(dirname "$OUT")"
read -r -s -p "OpenBao admin token: " TOK; echo
TOKEN_OUT=$(printf '%s\n' "$TOK" | kubectl -n openbao exec -i openbao-0 -- sh -c '
read -r BAO_TOKEN; export BAO_TOKEN BAO_ADDR=https://127.0.0.1:8200 BAO_SKIP_VERIFY=true
bao secrets list -format=json | grep -q "\"arcology/\"" || bao secrets enable -path=arcology -version=2 kv >/dev/null
printf "%s\n" "path \"arcology/data/*\" { capabilities = [\"create\",\"read\",\"update\"] }" \
  "path \"arcology/metadata/*\" { capabilities = [\"read\",\"list\"] }" | bao policy write arcology-root-material - >/dev/null
bao token create -policy=arcology-root-material -orphan -period=8760h -display-name=arcology-controller -field=token')
umask 177; printf '%s' "$TOKEN_OUT" > "$OUT"; unset TOK TOKEN_OUT
echo "done: mount arcology/ and policy arcology-root-material exist; the controller's token is in $OUT (not shown)."
