# Lab-suite runner (staged, not installed)

A second Forgejo Actions runner that can run `.forgejo/workflows/lab.yml`: the lab suites (`hack/lab/`) against the real cluster.
It is separate from the push CI runner (`deploy/ci/`), which stays as it is and never touches the cluster. Decision and trade-offs:
[docs/decisions/D9-lab-ci.md](../../docs/decisions/D9-lab-ci.md).

**Status: installed and running on lab-host** (`arcology-lab-runner.service`, since 2026-11-26). `.forgejo/workflows/lab.yml` and `acceptance.yml` are manual-dispatch only.
`acceptance-monitor.sh` (host timer on lab-host) sends Pushover for acceptance runs; see `docs/acceptance/README.md`.

| File | What it is |
|---|---|
| `Remfile` | Runner image: the CI image plus kubectl v1.35.5, sonobuoy 0.57.5, clusterctl v1.14.4 (A13), promtool 3.5.4 (A15), ssh client, python3, jq. Every download pinned to a SHA-256 |
| `compose-arcology-lab-runner.reml` | Pelagos compose project (own network 10.90.5.0/24, 4 GiB cap, secrets mounted read-only) |
| `runner-config.yml` | Label `lab:host`, one job at a time, 5 hour timeout |
| `entrypoint.sh` | Registers on first start; sets up ssh from the mounted secrets; refuses to start without them |
| `arcology-lab-runner.service` | systemd unit |
| `install.sh`, `uninstall.sh` | Run from the workstation. `install.sh` refuses unless the credentials below exist |

## Credentials (owner places these; nothing here creates them)

Directory `/srv/lab-storage/arcology-ci-lab/secrets/` on lab-host, mode 700, files mode 600:

| File | Purpose | Recommended scope |
|---|---|---|
| `kubeconfig` | kubectl for the suites | A dedicated ServiceAccount `arcology-lab-ci`, not the admin kubeconfig. The suites create namespaces, `VirtualizedControlPlane` and datastore objects, Secrets, KubeVirt VMs and RuntimeClasses, so the role is broad; bind it to a ClusterRole listing those resources, not `cluster-admin`, and never to lab-node7 workloads. The API address must be reachable from lab-host (tailnet `lab-node4.example.ts.net:6443`) |
| `id_ed25519` | ssh to the nodes (the Kata checks look at processes on lab-node9; `kata-node/install.sh` installs software) | A key used only for this, authorised on lab-node4 and lab-node9 only, ideally restricted with a forced command or limited sudo. Today the suites need `sudo` on lab-node9 for `ls /proc/<pid>/fd` and `kill` |
| `known_hosts` | pins the node host keys (the runner uses `StrictHostKeyChecking yes`) | `ssh-keyscan` of lab-node4 and lab-node9, checked by hand |

These credentials let a job change a cluster that also runs the owner's other workloads, so install the runner only when that is acceptable,
and rotate or remove the keys when it is not.

## Install, trigger, remove

```
deploy/ci-lab/install.sh              # from the workstation, after the credentials exist
deploy/ci-lab/uninstall.sh            # keeps state, caches, secrets
deploy/ci-lab/uninstall.sh --purge    # also deletes them
```

Trigger from the repository's Actions page: workflow `lab`, inputs `backend` (Plain or Kata), `runs` (3 for a gate), `suites` (empty for the
default set), `deploy` (build and deploy the manager for the commit first). A shutdown guard refuses to start if the nightly 21:00 power-off is
closer than the run needs. Results stay on the runner under `/data/results/<time>-<commit>-<backend>/`.

## Limits

- One job at a time, and a lab job blocks nothing else but must not overlap with manual runs: `preflight.sh` fails if lab namespaces exist.
- Kata runs need the Kata node (`make kata-node NODE=lab-node9`); pelagos#642 is fixed.
- Not scheduled. Add `on.schedule` to the workflow when the owner decides when (the lab powers on at 05:00).
