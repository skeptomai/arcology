# Runbook: a control plane took too long to become Available

**Alert:** `ArcologyTimeToAvailableHigh` (over 10 minutes from creation to Available).

**Steps.**
1. Find where it waited: `kubectl -n <ns> get vcp <name> -o yaml | grep -A3 "type:"`, and `kubectl -n <ns> get pods,events`.
2. Common causes: image pull on a cold node (the registry on lab-host is slow or down: `curl http://192.0.2.2:5004/v2/`), no node matches the backend's node selector (a Kata or KubeVirt node is down), or the pool was not Ready.
3. For KubeVirt, look at the VM: `kubectl -n <ns> get vm,vmi` and the guest console log container of the launcher pod.
4. If it is only slow on first use of a version (the image pull), nothing to fix; consider pre-pulling.
