#!/bin/sh
# Entrypoint for the lab-suite runner container. Registers on first start (token placed by install.sh), sets up ssh from the mounted
# secrets, then runs the daemon at low priority. Refuses to start without cluster credentials.
set -eu
mkdir -p /data/home/.ssh /data/work
[ -r /secrets/kubeconfig ] || { echo "missing /secrets/kubeconfig (see deploy/ci-lab/README.md, Credentials)" >&2; exit 1; }
[ -r /secrets/id_ed25519 ] && [ -r /secrets/known_hosts ] || { echo "missing /secrets/id_ed25519 or known_hosts" >&2; exit 1; }
cp /secrets/id_ed25519 /data/home/.ssh/id_ed25519; chmod 600 /data/home/.ssh/id_ed25519
cp /secrets/known_hosts /data/home/.ssh/known_hosts
# OpenSSH reads the passwd home (/root), not $HOME, so point /root/.ssh at the prepared directory.
mkdir -p /root && ln -sfn /data/home/.ssh /root/.ssh
printf 'Host *\n  StrictHostKeyChecking yes\n  IdentityFile ~/.ssh/id_ed25519\n  BatchMode yes\n' > /data/home/.ssh/config
if [ ! -f /data/.runner ]; then
  forgejo-runner register --no-interactive --config /etc/arcology-lab-runner.yml \
    --instance "${FORGEJO_INTERNAL_URL}" --token "$(cat /data/registration-token)" \
    --name "${RUNNER_NAME:-arcology-lab-lab-host}" --labels "lab:host"
  rm -f /data/registration-token
fi
exec nice -n 10 forgejo-runner daemon --config /etc/arcology-lab-runner.yml
