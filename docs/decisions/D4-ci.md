# D4: How CI runs

**Status:** decided 2026-11-24 (milestone M0). **Decision:** a repository-scoped Forgejo Actions
runner on lab-host, running as a Pelagos container in host mode.

## Context

The repository lives on the self-hosted Forgejo on lab-host, which had no CI runner. The options in
the plan were a Forgejo runner on lab-host, or a scheduled job like the existing nightly cluster
verification (with manual `make ci` until then).

## Decision

Run `forgejo-runner` as its own Pelagos compose project on lab-host (`deploy/ci/`):

- **Scope:** registered for `skeptomai/arcology` only, so no other repository can use it.
- **Mode:** jobs run in "host" mode inside the runner container, which carries the Go toolchain, git,
  curl, make and gcc. There is no container engine involved. The host's Docker socket belongs to
  TrueNAS and giving a CI runner access to it would be root-equivalent, so it is not exposed.
- **Limits:** one job at a time (`capacity: 1`), an 8 GiB memory cap, and low CPU priority (`nice`).
- **Workflows:** plain `run` steps only, in `.forgejo/workflows/ci.yml`. No third-party actions, so
  the image needs no Node. The job clones the repository with the per-job token.
- **Caches:** Go modules, the build cache and downloaded tools persist in `/cache`, so only the first
  run is slow.
- **Installation:** `deploy/ci/install.sh` and `uninstall.sh`, run from the workstation. The service is
  `arcology-runner.service`, separate from Forgejo's and the monitoring stack's units.

## Why

- It keeps CI next to the code, with no new infrastructure and no secrets leaving the LAN.
- Host mode avoids the container engine lab-host does not have, and avoids the TrueNAS Docker socket.
- A repository-scoped runner with a memory cap limits what a bad job can do.

## Evidence

- lab-host is a TrueNAS SCALE appliance with 30.7 GiB of RAM. `MemAvailable` reads about 3 GiB because
  it does not count the ZFS cache, but the cache holds 18.7 GiB and can shrink to a 1 GiB floor, and
  applications hold only about 6.8 GiB, so practical headroom is about 20 GiB [M, 2026-11-24].
- The first CI run on the runner (`make ci`: custom linter build, vet, and the envtest suite) passed
  on a fresh clone [M].

## Consequences

- CI shares a host with storage, Forgejo and monitoring. The memory cap, single job and low priority
  are the protection; a very heavy future job (for example a large integration suite) should be
  reconsidered, and the nested and lab test levels do not run here.
- Actions that need Node are unavailable until the image has it. Workflows should use plain steps.
- The runner's credential file (`/srv/lab-storage/arcology-ci/data/.runner`) is readable only by
  root on lab-host. The one-time registration token is deleted after the runner registers.

## Lessons from the install

- Register with a repository registration token from the API, not `forgejo-cli actions register
  --scope owner/repo` (that creates a runner scope that never gets signalled about new jobs). See
  `deploy/ci/README.md`.
- A repository's scaffolded GitHub workflows (`.github/workflows`) also queue on Forgejo and wait
  forever for a runner label that does not exist; delete them from a Forgejo-only repository.
- Creating a branch, even through the API, triggers workflows on it.

## Revisit if

CI jobs start to disturb lab-host's other services, a second repository needs CI (register another
scoped runner or widen the scope deliberately), or jobs need a container engine.
