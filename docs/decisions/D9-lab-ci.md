# D9: Lab suites in CI (staged)

**Status:** staged, not installed. Scheduling not decided.

**Context.** `make ci` (lint and L0 to L2) runs on every push on the lab-host runner (D4). The L5 and L6 suites (`hack/lab/`) run only on the real
lab cluster, take about an hour per full pass, change shared infrastructure, and the lab sleeps from 21:00 to 05:00.

**Decision.** Provide the capability without turning it on:
- a second runner, label `lab`, in its own compose project (`deploy/ci-lab/`), so the push runner never holds cluster credentials;
- a workflow `lab.yml` that runs only on manual dispatch (inputs: backend, runs, suites, deploy), with a shutdown guard;
- `hack/lab/run-all.sh` and `preflight.sh` as the single entry points, so a human and CI run exactly the same thing.

**Not decided (owner).** When it runs (nightly after the 05:00 startup, after each Pelagos release, or manual only); whether `deploy` should default on;
and how much cluster access the runner's credentials carry (see `deploy/ci-lab/README.md`).

**Consequences.** Enabling it means putting a kubeconfig and an ssh key on lab-host. A bad workflow change could then act on the cluster, so
`lab.yml` changes deserve review like a deploy script. Pull-request runs of the lab workflow are deliberately not enabled.
