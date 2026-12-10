# D2: endpoint strategy - proposed experiment (not yet run)

**Question.** Does each control plane get its own `LoadBalancer` address, or do many share one
address with SNI routing and TLS passthrough? Density is the goal and the lab MetalLB pool
(`198.51.100.240-.250`) has 11 addresses, of which Traefik uses one.

**Arithmetic first [M by construction].** Option (a) uses one address per control plane, so at most
about 10 control planes can be published in this lab; this alone rules (a) out as the only mode if the
goal is dozens of control planes per cluster. The experiment therefore tests whether (b) works, and
what it costs, not whether (a) is possible.

**Experiment (needs approval: it changes the live cluster).**
1. One namespace `arcology-d2-test`, removed at the end.
2. Twenty small TLS servers, each presenting a certificate for `cp-<n>.d2.test`, standing in for
   tenant apiservers (real apiservers would not change what is measured: the router only sees the
   TLS ClientHello).
3. One SNI router (a dedicated Traefik or Envoy instance with TLS passthrough, so the existing Traefik
   on `.240` is not touched) behind one new LoadBalancer address taken from the free end of the pool.
4. A client resolves each `cp-<n>.d2.test` to that one address and connects with a client certificate
   for its own server, 20 names, in parallel and repeatedly.

**Measured.** Addresses consumed (1 against 20); all 20 reachable by name; wrong SNI refused; handshake
latency through the router against direct; behaviour when one backend is down (the others unaffected);
router CPU and memory at 20 names and a steady request rate.

**Decision rule.** (b) is adopted if all 20 names work through one address, a down backend does not
disturb the others, and the added handshake latency is small against the measured p99 of the datastore
path (tens of milliseconds). Otherwise (a) stays the default and the density claim is limited by
addresses.

**Cleanup.** Delete the namespace and the router's Service; confirm the pool address is free again.
