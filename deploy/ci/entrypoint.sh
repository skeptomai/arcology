#!/bin/sh
# Entrypoint for the Arcology CI runner container.
#
# On first start it registers the runner with Forgejo using the repository registration token that
# install.sh placed at /data/registration-token, which creates the runner's credential file
# (/data/.runner), then deletes the token. After that it runs the runner daemon at a low CPU
# priority, so CI never competes with the services that share this host.
#
# Registration deliberately uses a registration token from the Forgejo API and not
# `forgejo forgejo-cli actions register --scope owner/repo`: the CLI records the runner under both
# the owner and the repository, which is a scope Forgejo never signals about new jobs, so the runner
# only ever sees jobs that already exist when it starts.
set -eu

mkdir -p /data/home /data/work

if [ ! -f /data/.runner ]; then
  forgejo-runner register --no-interactive \
    --config /etc/arcology-runner.yml \
    --instance "${FORGEJO_INTERNAL_URL}" \
    --token "$(cat /data/registration-token)" \
    --name "${RUNNER_NAME:-arcology-lab-host}" \
    --labels "self-hosted:host"
  rm -f /data/registration-token
fi

exec nice -n 10 forgejo-runner daemon --config /etc/arcology-runner.yml
