# API reference

Generated from `config/crd/bases` by `hack/gen-api-reference.py`; do not edit by hand. Regenerate with `make api-reference`.

## VirtualizedControlPlaneDataStore (`arcology.skeptomai.com/v1alpha1`, Cluster-scoped)

Plural `virtualizedcontrolplanedatastores`, short names: none. Served: True, storage: True.

Printer columns: `Type` (`.spec.type`), `Tenants` (`.status.tenants`), `Max` (`.spec.maxTenants`), `Ready` (`.status.conditions[?(@.type=="Ready")].status`), `Age` (`.metadata.creationTimestamp`)

### spec

| Field | Type | Required | Description |
|---|---|---|---|
| `credentialsSecretRef` | object |  | credentialsSecretRef names the Secret holding administrator credentials for the pool. A namespace is required because this kind is cluster-scoped and the Secret is not. K8s convention (references): {field}Ref naming. |
| `credentialsSecretRef.name` | string |  | name is unique within a namespace to reference a secret resource. |
| `credentialsSecretRef.namespace` | string |  | namespace defines the space within which the secret name must be unique. |
| `endpoints` | []string |  | endpoints are the addresses clients connect to. |
| `maxTenants` | integer | yes | maxTenants is how many control planes may bind to this pool. A value of 1 makes the pool dedicated to a single control plane. (min `1`; max `1000`; format `int32`) |
| `sizeLimitBytes` | integer |  | sizeLimitBytes is the storage quota the pool is configured with (for etcd, --quota-backend-bytes). The datastore cannot report its own quota, so it is declared here. The controller compares the pool's size with it, raises Full early and exports both as metrics; the quota is pool-wide, so one tenant filling its range blocks every tenant. (min `1048576`; format `int64`) |
| `type` | string | yes | type is the kind of datastore the pool provides. (one of: `Etcd`, `KinePostgres`) |

### status

| Field | Type | Required | Description |
|---|---|---|---|
| `conditions` | []object |  | conditions report the state of the pool. See conditions.go for the types. K8s convention: metav1.Condition with per-condition observedGeneration. |
| `conditions[].lastTransitionTime` | string | yes | lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable. (format `date-time`) |
| `conditions[].message` | string | yes | message is a human readable message indicating details about the transition. This may be an empty string. (maxLength `32768`) |
| `conditions[].observedGeneration` | integer |  | observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance. (min `0`; format `int64`) |
| `conditions[].reason` | string | yes | reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty. (pattern `^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`; minLength `1`; maxLength `1024`) |
| `conditions[].status` | string | yes | status of the condition, one of True, False, Unknown. (one of: `True`, `False`, `Unknown`) |
| `conditions[].type` | string | yes | type of condition in CamelCase or in foo.example.com/CamelCase. (pattern `^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])$`; maxLength `316`) |
| `databaseSizeBytes` | integer |  | databaseSizeBytes is the pool's current database size, where the type reports one. (min `0`; format `int64`) |
| `lastMaintenanceTime` | string |  | lastMaintenanceTime is when the pool was last compacted and defragmented by the controller. (format `date-time`) |
| `observedGeneration` | integer |  | observedGeneration is the spec generation the controller last acted on. (format `int64`) |
| `tenants` | integer |  | tenants is how many control planes are bound to the pool. (min `0`; format `int32`) |

## VirtualizedControlPlane (`arcology.skeptomai.com/v1alpha1`, Namespaced-scoped)

Plural `virtualizedcontrolplanes`, short names: vcp. Served: True, storage: True.

Printer columns: `Ready` (`.status.conditions[?(@.type=="Ready")].status`), `Available` (`.status.conditions[?(@.type=="Available")].status`), `Version` (`.spec.version`), `Backend` (`.spec.virtualization.backend`), `Endpoint` (`.spec.controlPlaneEndpoint.host`), `Age` (`.metadata.creationTimestamp`)

### spec

| Field | Type | Required | Description |
|---|---|---|---|
| `addons` | object |  | addons selects the tenant-side addons. The empty default makes the object exist so that its children's defaults apply. (default `{}`) |
| `addons.coreDNS` | string |  | coreDNS installs CoreDNS in the tenant cluster. (one of: `Enabled`, `Disabled`; default `Enabled`) |
| `components` | object |  | components tunes the control plane components. |
| `components.apiServer` | object |  | apiServer tunes kube-apiserver. |
| `components.apiServer.extraArgs` | []string |  | extraArgs are appended to the component's command line. |
| `components.apiServer.resources` | object |  | resources override the component's requests and limits. |
| `components.apiServer.resources.claims` | []object |  | Claims lists the names of resources, defined in spec.resourceClaims, that are used by this container. This field depends on the DynamicResourceAllocation feature gate. This field is immutable. It can only be set for containers. |
| `components.apiServer.resources.claims[].name` | string | yes | Name must match the name of one entry in pod.spec.resourceClaims of the Pod where this field is used. It makes that resource available inside a container. |
| `components.apiServer.resources.claims[].request` | string |  | Request is the name chosen for a request in the referenced claim. If empty, everything from the claim is made available, otherwise only the result of this request. |
| `components.apiServer.resources.limits` | object |  | Limits describes the maximum amount of compute resources allowed. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `components.apiServer.resources.requests` | object |  | Requests describes the minimum amount of compute resources required. If Requests is omitted for a container, it defaults to Limits if that is explicitly specified, otherwise to an implementation-defined value. Requests cannot exceed Limits. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `components.controllerManager` | object |  | controllerManager tunes kube-controller-manager. |
| `components.controllerManager.extraArgs` | []string |  | extraArgs are appended to the component's command line. |
| `components.controllerManager.resources` | object |  | resources override the component's requests and limits. |
| `components.controllerManager.resources.claims` | []object |  | Claims lists the names of resources, defined in spec.resourceClaims, that are used by this container. This field depends on the DynamicResourceAllocation feature gate. This field is immutable. It can only be set for containers. |
| `components.controllerManager.resources.claims[].name` | string | yes | Name must match the name of one entry in pod.spec.resourceClaims of the Pod where this field is used. It makes that resource available inside a container. |
| `components.controllerManager.resources.claims[].request` | string |  | Request is the name chosen for a request in the referenced claim. If empty, everything from the claim is made available, otherwise only the result of this request. |
| `components.controllerManager.resources.limits` | object |  | Limits describes the maximum amount of compute resources allowed. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `components.controllerManager.resources.requests` | object |  | Requests describes the minimum amount of compute resources required. If Requests is omitted for a container, it defaults to Limits if that is explicitly specified, otherwise to an implementation-defined value. Requests cannot exceed Limits. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `components.scheduler` | object |  | scheduler tunes kube-scheduler. |
| `components.scheduler.extraArgs` | []string |  | extraArgs are appended to the component's command line. |
| `components.scheduler.resources` | object |  | resources override the component's requests and limits. |
| `components.scheduler.resources.claims` | []object |  | Claims lists the names of resources, defined in spec.resourceClaims, that are used by this container. This field depends on the DynamicResourceAllocation feature gate. This field is immutable. It can only be set for containers. |
| `components.scheduler.resources.claims[].name` | string | yes | Name must match the name of one entry in pod.spec.resourceClaims of the Pod where this field is used. It makes that resource available inside a container. |
| `components.scheduler.resources.claims[].request` | string |  | Request is the name chosen for a request in the referenced claim. If empty, everything from the claim is made available, otherwise only the result of this request. |
| `components.scheduler.resources.limits` | object |  | Limits describes the maximum amount of compute resources allowed. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `components.scheduler.resources.requests` | object |  | Requests describes the minimum amount of compute resources required. If Requests is omitted for a container, it defaults to Limits if that is explicitly specified, otherwise to an implementation-defined value. Requests cannot exceed Limits. More info: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/ |
| `controlPlaneEndpoint` | object |  | controlPlaneEndpoint is where the API is served. CAPI contract: spec.controlPlaneEndpoint. Because this controller generates the endpoint, the controller writes it. This is the one place the controller writes to spec, so GitOps manifests must leave it out and the controller must use its own field manager. |
| `controlPlaneEndpoint.host` | string |  | host is the address or DNS name of the API server. (minLength `1`; maxLength `512`) |
| `controlPlaneEndpoint.port` | integer |  | port is the TCP port of the API server. (min `1`; max `65535`; format `int32`) |
| `dataStoreRef` | object | yes | dataStoreRef binds the control plane to a datastore pool. |
| `dataStoreRef.backup` | object |  | backup configures scheduled backups of this tenant's data. |
| `dataStoreRef.backup.keep` | integer |  | keep is how many backups to retain. (min `1`; max `1000`; format `int32`) |
| `dataStoreRef.backup.schedule` | string | yes | schedule is a cron expression. (minLength `1`; maxLength `128`) |
| `dataStoreRef.deletePolicy` | string |  | deletePolicy says whether the tenant's data is kept when the control plane is deleted. (one of: `Retain`, `Delete`; default `Retain`) |
| `dataStoreRef.name` | string | yes | name is the VirtualizedControlPlaneDataStore to bind to. It cannot be changed in this version; moving a tenant between pools is a planned feature. (minLength `1`; maxLength `253`) |
| `identity` | object |  | identity wires the control plane to a SPIFFE trust domain. |
| `identity.trustDomain` | string | yes | trustDomain is the SPIFFE trust domain the control plane belongs to. (minLength `1`; maxLength `255`) |
| `network` | object | yes | network describes how the control plane is exposed. |
| `network.address` | string |  | address pins the endpoint address, if one is wanted. (maxLength `45`) |
| `network.dnsNames` | []string |  | dnsNames become subject alternative names on the API server certificate. |
| `network.nodeConnectivity` | string |  | nodeConnectivity is how the control plane reaches workers. Direct is the default. (one of: `Direct`, `Konnectivity`; default `Direct`) |
| `network.podCIDR` | string | yes | podCIDR is the pod network of the tenant cluster. (maxLength `49`) |
| `network.serviceCIDR` | string | yes | serviceCIDR is the service network of the tenant cluster. (maxLength `49`) |
| `network.serviceType` | string |  | serviceType is how the API endpoint is exposed. (one of: `LoadBalancer`, `ClusterIP`, `SharedSNI`; default `LoadBalancer`) |
| `pki` | object |  | pki configures certificate issuance. The empty default makes the object exist so that its children's defaults apply. (default `{}`) |
| `pki.certificateValiditySeconds` | integer |  | certificateValiditySeconds is how long issued certificates are valid. (min `3600`; max `315360000`; format `int32`) |
| `pki.issuerRef` | object |  | issuerRef names the cert-manager issuer when mode is CertManager. |
| `pki.issuerRef.group` | string |  | group of the referent. (maxLength `253`) |
| `pki.issuerRef.kind` | string | yes | kind of the referent. (minLength `1`; maxLength `63`) |
| `pki.issuerRef.name` | string | yes | name of the referent. (minLength `1`; maxLength `253`) |
| `pki.mode` | string |  | mode selects who issues the certificates. (one of: `BuiltIn`, `CertManager`; default `BuiltIn`) |
| `pki.rotateBeforeSeconds` | integer |  | rotateBeforeSeconds is how long before expiry certificates are replaced. (min `60`; max `315360000`; format `int32`) |
| `replicas` | integer |  | replicas is the number of API server replicas. CAPI contract: spec.replicas, also the scale subresource's spec path. (min `1`; max `9`; format `int32`) |
| `upgrade` | object |  | upgrade controls how version changes roll out. The empty default makes the object exist so that its children's defaults apply. (default `{}`) |
| `upgrade.maxUnavailable` | integer |  | maxUnavailable is how many replicas may be down during a rollout. (min `0`; max `8`; format `int32`) |
| `upgrade.onFailure` | string |  | onFailure is what happens when a rollout stops making progress. Pause is the only value for now; Rollback is planned. (one of: `Pause`; default `Pause`) |
| `version` | string | yes | version is the Kubernetes version of the control plane, for example v1.35.5. CAPI contract: spec.version, a required string of 1 to 256 characters. (minLength `1`; maxLength `256`) |
| `virtualization` | object | yes | virtualization chooses the runtime that hosts the control plane. |
| `virtualization.backend` | string | yes | backend is the runtime that hosts the control plane. It cannot be changed after creation: a Kata pod and a KubeVirt VM are different objects. (one of: `Kata`, `KubeVirt`, `Plain`) |
| `virtualization.kata` | object |  | kata holds Kata-only settings. |
| `virtualization.kata.nodeSelector` | object |  | nodeSelector restricts the control plane to nodes where Kata is installed. |
| `virtualization.kata.runtimeClassName` | string |  | runtimeClassName is the RuntimeClass that selects the Kata runtime. (default `kata`; minLength `1`; maxLength `253`) |
| `virtualization.kubeVirt` | object |  | kubeVirt holds KubeVirt-only settings. |
| `virtualization.kubeVirt.evictionStrategy` | string |  | evictionStrategy says what a node drain does to a virtual machine. None (the default): the VM's pod is evicted like any pod (the PodDisruptionBudget keeps another replica serving) and the VM starts again on another node, about one boot later. LiveMigrate and LiveMigrateIfPossible ask KubeVirt to move the running VM first; that needs storage and a network the VM can be migrated with (not a container disk with virtiofs shares, as used in the lab), otherwise the drain blocks until it times out. (one of: `None`, `LiveMigrate`, `LiveMigrateIfPossible`; default `None`) |
| `virtualization.kubeVirt.image` | string | yes | image is the guest image reference containing the control plane binaries. With no tag or digest it is a repository and the Kubernetes version is its tag (one image per version, so an upgrade changes the image); with a tag or digest it is used as given. (minLength `1`; maxLength `512`) |
| `virtualization.kubeVirt.materialDelivery` | string |  | materialDelivery says how rotated Secrets reach the running guest. VirtioFS propagates updates to a running guest; CloudInit delivers once at boot and never updates. (one of: `VirtioFS`, `CloudInit`; default `VirtioFS`) |
| `virtualization.kubeVirt.nodeSelector` | object |  | nodeSelector restricts the virtual machines to nodes with these labels (nodes where KubeVirt runs guests). |
| `virtualization.kubeVirt.storageClassName` | string |  | storageClassName is the storage class for the guest disk. (minLength `1`; maxLength `253`) |
| `virtualization.plain` | object |  | plain holds Plain-only settings. |
| `virtualization.plain.nodeSelector` | object |  | nodeSelector restricts the control plane pods to nodes with these labels. Operators use it to keep control planes off nodes that belong to something else. |

### status

| Field | Type | Required | Description |
|---|---|---|---|
| `availableReplicas` | integer |  | availableReplicas is the number of replicas that are available. CAPI contract: status.availableReplicas. (format `int32`) |
| `backup` | object |  | backup reports the last on-demand backup (annotation arcology.skeptomai.com/backup-now). |
| `backup.lastBackupID` | string |  | lastBackupID is the id of the last successful backup, the value to put in the restore-from annotation. (maxLength `253`) |
| `backup.lastBackupTime` | string |  | lastBackupTime is when that backup finished. (format `date-time`) |
| `backup.lastRequest` | string |  | lastRequest is the value of the backup-now annotation that this status answers. (maxLength `253`) |
| `backup.message` | string |  | message says why the last attempt failed, if it did. (maxLength `1024`) |
| `certificatesExpire` | string |  | certificatesExpire is the earliest expiry among the control plane's certificates. (format `date-time`) |
| `conditions` | []object |  | conditions report the state of the control plane. See conditions.go for the types. K8s convention: metav1.Condition with per-condition observedGeneration. |
| `conditions[].lastTransitionTime` | string | yes | lastTransitionTime is the last time the condition transitioned from one status to another. This should be when the underlying condition changed. If that is not known, then using the time when the API field changed is acceptable. (format `date-time`) |
| `conditions[].message` | string | yes | message is a human readable message indicating details about the transition. This may be an empty string. (maxLength `32768`) |
| `conditions[].observedGeneration` | integer |  | observedGeneration represents the .metadata.generation that the condition was set based upon. For instance, if .metadata.generation is currently 12, but the .status.conditions[x].observedGeneration is 9, the condition is out of date with respect to the current state of the instance. (min `0`; format `int64`) |
| `conditions[].reason` | string | yes | reason contains a programmatic identifier indicating the reason for the condition's last transition. Producers of specific condition types may define expected values and meanings for this field, and whether the values are considered a guaranteed API. The value should be a CamelCase string. This field may not be empty. (pattern `^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`; minLength `1`; maxLength `1024`) |
| `conditions[].status` | string | yes | status of the condition, one of True, False, Unknown. (one of: `True`, `False`, `Unknown`) |
| `conditions[].type` | string | yes | type of condition in CamelCase or in foo.example.com/CamelCase. (pattern `^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])$`; maxLength `316`) |
| `dataStoreBoundName` | string |  | dataStoreBoundName is the datastore pool actually bound, which can differ from the requested one while a move is in progress. (maxLength `253`) |
| `initialization` | object |  | initialization reports first-time readiness. CAPI contract: status.initialization.controlPlaneInitialized. |
| `initialization.controlPlaneInitialized` | boolean |  | controlPlaneInitialized is true once the API server has answered through its endpoint. CAPI contract: mandatory. |
| `observedGeneration` | integer |  | observedGeneration is the spec generation the controller last acted on. K8s convention and kstatus. (format `int64`) |
| `readyReplicas` | integer |  | readyReplicas is the number of replicas that are ready. CAPI contract: status.readyReplicas. (format `int32`) |
| `replicas` | integer |  | replicas is the number of replicas that exist. CAPI contract: status.replicas, the scale subresource's status path. (format `int32`) |
| `restore` | object |  | restore reports the restore requested with the annotation arcology.skeptomai.com/restore-from. |
| `restore.id` | string | yes | id is the backup being restored (the restore-from annotation's value). (maxLength `253`) |
| `restore.message` | string |  | message carries the error of a Failed restore. (maxLength `1024`) |
| `restore.phase` | string | yes | phase is Stopping, Restoring, Completed or Failed. (one of: `Stopping`, `Restoring`, `Completed`, `Failed`) |
| `restore.startedTime` | string |  | startedTime is when the restore began. (format `date-time`) |
| `selector` | string |  | selector is a label selector for the workload, as a string, for the scale subresource. CAPI contract: scale subresource selector path. (maxLength `4096`) |
| `upToDateReplicas` | integer |  | upToDateReplicas is the number of replicas running the desired version. CAPI contract: status.upToDateReplicas. (format `int32`) |
| `versions` | []object |  | versions lists the versions currently running, oldest first. CAPI contract: status.versions, a list of {version, replicas} (status.version is deprecated, so it is not used). Confirmed against cluster.x-k8s.io/v1beta2 StatusVersion. |
| `versions[].replicas` | integer |  | replicas is the number of replicas at this version. (min `1`; format `int32`) |
| `versions[].version` | string | yes | version is the Kubernetes version. (minLength `1`; maxLength `256`) |
