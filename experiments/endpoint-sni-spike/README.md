# Endpoint spike (D2): many control planes behind one address

Run 2026-11-24 on the lab cluster (lab-node4-6, lab-node8-9; lab-node7 is off limits and was untouched). `run.sh`
creates everything in the namespace `arcology-d2-test`; `teardown.sh` removed it and confirmed the
address was free again. Raw output: `results/`.

**Set-up.** Twenty nginx pods, each with its own certificate for `cp-N.d2.test` and requiring a client
certificate (stand-ins for tenant apiservers: the router only sees the TLS ClientHello). One Traefik
3.6.13 instance as an SNI router with TLS passthrough (a dedicated instance, so the cluster's own Traefik
on `.240` was not touched), behind one MetalLB address, `198.51.100.249`. A client pod in the cluster.

**Results [M], one run.**

| Check | Result |
|---|---|
| Addresses used | 1 for 20 names (option (a) would use 20; the pool holds 11) |
| 20 names, SNI and client certificate verified end to end through the one address | 20 of 20 |
| Unknown SNI | refused (the router has no route, no certificate to present) |
| No client certificate | refused by the backend (end-to-end TLS, the router never terminates) |
| New connection (handshake and one request), p50 / p99, over 200 runs | via LB address 16.2 / 20.3 ms; via router ClusterIP 16.9 / 21.5 ms; backend direct 2.9 / 4.0 ms |
| One backend deleted | its name fails, the other 19 keep working |
| Router at 20 names after about 600 connections | 41 mCPU, 105 MiB |

**Reading.** The router adds about 13 ms to **establishing** a connection. An apiserver client
keeps connections open, so this is paid once per connection, not per request. Not measured: throughput
of long-lived watches through the router, router failure (one replica here), or a real apiserver behind it.
