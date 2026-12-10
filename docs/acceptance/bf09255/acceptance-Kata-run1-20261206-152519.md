# Acceptance report: Kata, run 1, 2026-12-06T16:31:18+00:00

Controller image: 192.0.2.2:5004/arcology/manager:bf09255

| Criterion | Result | Suite | Evidence |
|---|---|---|---|
| backend-specific | PASS | SUITE-kata | == summary: 13 passed, 0 failed (log: results/kata-20261206-161432.txt) |
| A1 | PASS | SUITE-e2e | == summary: 21 passed, 0 failed (log: results/e2e-Kata-20261206-152519.txt) |
| A2 | PASS | SUITE-worker | == summary: 42 passed, 0 failed (log: results/worker-20261206-154949.txt) |
| A3 | PASS | SUITE-worker | == summary: 42 passed, 0 failed (log: results/worker-20261206-154949.txt) |
| A4 | PASS | SUITE-e2e | == summary: 21 passed, 0 failed (log: results/e2e-Kata-20261206-152519.txt) |
| A5 | PASS | SUITE-lifecycle | == summary: 22 passed, 0 failed (log: results/lifecycle-20261206-152718.txt) |
| A6 | PASS | SUITE-lifecycle | == summary: 22 passed, 0 failed (log: results/lifecycle-20261206-152718.txt) |
| A7 | PASS | SUITE-lifecycle | == summary: 22 passed, 0 failed (log: results/lifecycle-20261206-152718.txt) |
| A8 | PASS | SUITE-reliability | == summary: 6 passed, 0 failed (log: results/reliability-20261206-161904.txt) |
| A9 | PASS | SUITE-drills | == summary: 11 passed, 0 failed (log: results/drills-20261206-160339.txt) |
| A10 | PASS | SUITE-drills | == summary: 11 passed, 0 failed (log: results/drills-20261206-160339.txt) |
| A11 | PASS | SUITE-backup | == summary: 11 passed, 0 failed (log: results/backup-20261206-161641.txt) |
| A12 | PASS | SUITE-lifecycle | == summary: 22 passed, 0 failed (log: results/lifecycle-20261206-152718.txt) |
| A13 | N/A | SUITE-capi | Plain only by decision (hack/lab/README.md): core-controller code shared by both backends |
| A14 | PASS | result tables | docs/results/ |
| A15 | PASS | A15-alerts |  |

Notes:
- A13 is Plain only by decision (hack/lab/README.md); N/A on the other backends.
- A14 is checked by the presence of the M14 result tables; it is not re-measured.
- A15 here is the alert rule unit tests (promtool). The game day (gameday.sh) is run once per gate, and the runbook-followed exercise was waived by the owner (2026-11-29); neither is part of this run.
