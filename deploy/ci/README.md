# CI runner (lab-host)

The Forgejo Actions runner that runs `.forgejo/workflows/ci.yml`. Decision and rationale:
[docs/decisions/D4-ci.md](../../docs/decisions/D4-ci.md).

| File | What it is |
|---|---|
| `Remfile` | The runner image: the Go toolchain plus the pinned `forgejo-runner` binary |
| `compose-arcology-runner.reml` | The Pelagos compose project (network, binds, 8 GiB memory cap) |
| `runner-config.yml` | Runner settings: one job at a time, host mode, 45 minute timeout |
| `entrypoint.sh` | Creates the runner credential on first start, then runs the daemon at low priority |
| `arcology-runner.service` | The systemd unit |
| `install.sh`, `uninstall.sh` | Run from the workstation; install and remove everything |

## Install and remove

```
deploy/ci/install.sh
deploy/ci/uninstall.sh            # keeps state and caches
deploy/ci/uninstall.sh --purge    # also deletes them
```

`install.sh` copies the files to `/srv/lab-storage/opt/arcology-ci/`, builds the image on lab-host
with `pelagos build`, generates a shared secret once (never printed), registers a runner scoped to
`skeptomai/arcology` through the Forgejo CLI, and installs and starts the service. After
`uninstall.sh`, delete the runner entry in the Forgejo web UI.

## Operating it

- Status: `ssh root@lab-host 'systemctl status arcology-runner'`.
- Logs: `ssh root@lab-host 'pelagos logs arcology-ci-arcology-runner'`.
- Restart: `ssh root@lab-host 'systemctl restart arcology-runner'` (the unit owns the container, so do
  not restart it with raw `pelagos` commands).
- Job output and results are in the repository's Actions page in Forgejo.
- Upgrading the runner: change `RUNNER_VERSION` and `RUNNER_SHA256` in the `Remfile` (take the hash
  from the release's `.sha256` asset), the image tag in the compose file and `install.sh`, then
  uninstall and install.

## Registration gotcha

Register the runner with a repository registration token from the Forgejo API, which is what
`install.sh` does. Do **not** use `forgejo forgejo-cli actions register --scope owner/repo`: it
records the runner under both the owner and the repository, a scope Forgejo never signals about
new jobs. The symptom is a runner that is online and polling but only ever runs jobs that
already existed when it started, while newer runs sit in the waiting state. The tell is a
runner row with both `owner_id` and `repo_id` set.

## Limits to know

One job runs at a time, capped at 8 GiB of memory and run at low CPU priority, because lab-host is a
shared storage and monitoring host. Jobs run in host mode inside the container; there is no
container engine, so workflow steps must be plain `run` steps (no actions that need Node).
