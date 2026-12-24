# CLI reference

This reference records the actual help output of the source checkout's Linux
commands. The core candidate archive contains five binaries; other commands
require a source build. See [candidate bundle](CANDIDATE-BUNDLE.md) and
[React preview bundle](REACT-PREVIEW-BUNDLE.md) for scope and installation.

- Local synthetic experience: ccp-demo; no credentials or cluster required.
- Live Console: ccp-console, explicitly authorized read-only cluster access.
- Service and schema administration: compute-control-panel and migrate; use
  the documented deployment procedures, not automatic production changes.
- ccp-pd-cleanup is a restricted operator cleanup worker, not a generic repair
  command. Never run it automatically based on doctor output.
- ccp-benchmark is an opt-in analytical benchmark, not hardware attestation.
- kueue-observe, network-observe (Linux), and redfish-observe require their
  documented access and scope. host-anchor is an internal signing component.
- Provider smoke binaries are explicitly gated disposable-lab tools. Their
  help invocations can refuse execution rather than print flags.

The flags here are checked against offline, empty-environment help
invocations by `go test ./internal/clidoc`. Consult the corresponding
operation guide before running anything other than help/version.

## ccp-benchmark

### Flags

`-help`, `-model-revision`, `-raw`, `-run`, `-scenario`, `-sha256`, `-version`

### Help output

```text
Usage of ccp-benchmark:
  -model-revision string
        expected model revision
  -raw string
        path to original JSONL artifact
  -run string
        expected run ID
  -scenario string
        expected workload scenario
  -sha256 string
        independently supplied lowercase SHA-256
  -version
        print build identity and exit
Use ccp-benchmark memory -help for analytical memory estimates; scan -help for nominal SLO reports; calibrate -help for sampled memory comparison.
```

## ccp-console

### Flags

`-addr`, `-admin-bcrypt-file`, `-admin-user`, `-check-config`, `-check-node-source`, `-cluster`, `-gpu-reference-enable`, `-gpu-reference-namespace`, `-gpu-reference-node`, `-gpu-reference-node-uid`, `-gpu-reference-resource`, `-gpu-reference-socket`, `-gpu-reference-token-file`, `-gpu-resources`, `-host-inventory-ca`, `-host-inventory-cert`, `-host-inventory-cluster-scope`, `-host-inventory-cluster-uid`, `-host-inventory-enable`, `-host-inventory-fabric`, `-host-inventory-gpu`, `-host-inventory-grant-file`, `-host-inventory-key`, `-host-inventory-model`, `-host-inventory-origin`, `-host-inventory-pool`, `-host-inventory-provider`, `-host-inventory-publisher-uid`, `-host-inventory-reader-gid`, `-host-inventory-shape`, `-kube-api`, `-kube-ca`, `-kube-token-file`, `-project`, `-tenant`, `-tls-cert`, `-tls-key`, `-ui-enable`, `-ui-react`, `-version`

### Help output

```text
Usage of ccp-console:
  -addr string
        explicit loopback HTTPS address (default "127.0.0.1:8443")
  -admin-bcrypt-file string
        file containing pre-provisioned bcrypt verifier
  -admin-user string
        configured administrator username
  -check-config
        validate local configuration without listening or contacting Kubernetes
  -check-node-source
        verify configured Kubernetes Node inventory read without listening
  -cluster string
        trusted cluster ID
  -gpu-reference-enable
        explicitly enable local read-only GPU references (Linux only)
  -gpu-reference-namespace string
        operator-bound Pod namespace
  -gpu-reference-node string
        operator-pinned local Node name
  -gpu-reference-node-uid string
        operator-pinned local Node UID
  -gpu-reference-resource string
        one allowlisted GPU resource name
  -gpu-reference-socket string
        local kubelet PodResources Unix socket
  -gpu-reference-token-file string
        separate scoped ServiceAccount token file
  -gpu-resources string
        comma-separated explicit extended resource names
  -host-inventory-ca string
        dedicated service CA file
  -host-inventory-cert string
        dedicated mTLS client certificate file
  -host-inventory-cluster-scope string
        authorized cluster scope
  -host-inventory-cluster-uid string
        trusted physical cluster UID
  -host-inventory-enable
        explicitly enable the Linux Host Inventory API
  -host-inventory-fabric string
        trusted fabric ID
  -host-inventory-gpu string
        trusted GPU ID
  -host-inventory-grant-file string
        independently published user grant file
  -host-inventory-key string
        dedicated mTLS client key file
  -host-inventory-model string
        trusted model ID
  -host-inventory-origin string
        trusted service HTTPS origin
  -host-inventory-pool string
        trusted pool ID
  -host-inventory-provider string
        trusted provider ID
  -host-inventory-publisher-uid string
        trusted grant publisher UID
  -host-inventory-reader-gid string
        dedicated read-only grant GID
  -host-inventory-shape string
        trusted shape ID
  -kube-api string
        Kubernetes HTTPS origin
  -kube-ca string
        Kubernetes CA file
  -kube-token-file string
        rotatable read-only ServiceAccount token file
  -project string
        trusted project ID
  -tenant string
        trusted tenant ID
  -tls-cert string
        TLS certificate file
  -tls-key string
        TLS private key file
  -ui-enable
        explicitly enable local read-only Live browser UI
  -ui-react
        explicitly enable the embedded React Live preview
  -version
        print build identity and exit (standalone flag)
```

## ccp-demo

### Flags

`-addr`, `-ui-react`, `-version`

### Help output

```text
Usage of ccp-demo:
  -addr string
        loopback-only Demo HTTP address (default "127.0.0.1:8081")
  -ui-react
        explicitly enable the embedded React Demo preview
  -version
        print version and exit
```

## ccp-pd-cleanup

### Flags

`--config`, `--help`, `--version`

### Help output

```text
Usage: ccp-pd-cleanup --config /absolute/path/worker.json | --version | --help
```

## compute-control-panel

### Flags

`--capabilities`, `--check-pool-database`, `--html`, `--native-batch-class-digest`, `--observe-metax`, `--observe-node-gpu`, `--observe-node-metax`, `--observe-node-nvidia`, `--observe-nvidia`, `--render-native-batch-admission`, `--serve-native-batch`, `--status`, `--version`

### Help output

```text
Usage: compute-control-panel [--version | --serve-native-batch | --render-native-batch-admission | --native-batch-class-digest | --check-pool-database | --observe-nvidia | --observe-node-nvidia | --observe-node-gpu | --observe-metax | --observe-node-metax]
With no arguments, start the metadata/health listener.
--serve-native-batch explicitly starts the loopback development mTLS API and native worker.
--render-native-batch-admission emits required Kubernetes admission manifests; --native-batch-class-digest prints the immutable class digest.
All three use CCP_NATIVE_BATCH_CONFIG_FILE; credentials remain in separate files.
--check-pool-database validates candidate Pool database credentials and exits without listening.
Configure CCP_POOL_IDENTITY_DSN_FILE, CCP_POOL_READER_DSN_FILE, CCP_POOL_IDENTITY_LOGIN,
CCP_POOL_READER_LOGIN, CCP_POOL_DATABASE and CCP_POOL_HOST_ROUTES (required or not-required).
--observe-nvidia compares local NVML and nvidia-smi observations without listening.
Append --html to an NVIDIA observation command for a private, offline report (JSON remains the default).
Configure CCP_NVML_PROBE, CCP_NVIDIA_SMI and independently recorded CCP_EXPECTED_GPU_UUIDS.
--observe-node-nvidia adds a pinned Kubernetes Node API check; never starts a listener.
Append --capabilities to --observe-node-nvidia for a separate unsigned device capability JSON report.
Also configure CCP_GPU_API_SERVER, CCP_GPU_API_CA_FILE, CCP_GPU_API_TOKEN_FILE, CCP_GPU_NODE_NAME and CCP_GPU_NODE_UID.
--observe-node-gpu adds namespace-scoped kubelet references in the same Node identity bracket (Linux only).
Also configure CCP_GPU_NAMESPACE and CCP_GPU_PODRESOURCES_SOCKET.
--observe-metax emits a local unsigned JSON capability report; configure CCP_METAX_SMI (absolute path).
--observe-node-metax adds pinned Node checks using the same API configuration.
Append --status to --observe-node-metax for bracketed memory, driver and MACA observations.
Configure CCP_METAX_EXPECTED_BINDINGS: independent BDF,function,UUID tuples separated by whitespace; use - for absent PF UUID.
```

## host-anchor

### Flags

`--help`, `--version`

### Help output

```text
Usage: host-anchor
       host-anchor --help
       host-anchor --version

Independent host revocation CRL anchor signer.
Required environment variables:
  CCP_HOST_ANCHOR_DATABASE_URL
  CCP_HOST_ANCHOR_CREDENTIAL_DIR
  CCP_HOST_ANCHOR_SCOPE
  CCP_HOST_ANCHOR_LISTEN_ADDR
  CCP_HOST_ANCHOR_HEALTH_ADDR
```

## kueue-observe

### Flags

`-ca`, `-generation`, `-job`, `-kueue-api-version`, `-namespace`, `-tenant`, `-token`, `-uid`, `-version`, `-workload`

### Help output

```text
Usage: kueue-observe [flags]
Inspect an existing, UID-pinned Kubernetes Job (read-only).
Set KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT_HTTPS when running an observation.
  -ca string
        mounted Kubernetes API CA path (default "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt")
  -generation uint
        expected desired generation
  -job string
        existing Kubernetes Job name
  -kueue-api-version string
        pinned Kueue API version (v1beta2 is read-only candidate) (default "v1beta1")
  -namespace string
        authorized Kubernetes namespace
  -tenant string
        expected CCP tenant ID
  -token string
        mounted ServiceAccount token path (default "/var/run/secrets/kubernetes.io/serviceaccount/token")
  -uid string
        immutable expected Kubernetes Job UID
  -version
        print version and exit
  -workload string
        expected CCP Workload ID
```

## kueue-provider-smoke

### Flags

No flags are printed by these invocations.

### Help output

```text
kueue-provider-smoke: unknown kueue-provider-smoke command
```

## migrate

### Flags

`--help`, `--version`

### Help output

```text
Usage: migrate
       migrate --help
       migrate --version

Applies forward-only SQL migrations on PostgreSQL 16 or newer.
Set DATABASE_URL to the PostgreSQL connection string.
MIGRATIONS_DIR defaults to ./migrations.
```

## network-observe

### Flags

`-rdma-diagnose`, `-rdma-interval`, `-sysfs-root`

### Help output

```text
Usage of network-observe:
  -rdma-diagnose
        include read-only RDMA evidence diagnostics (requires -rdma-interval)
  -rdma-interval duration
        two-read RDMA standard counter window (100ms to 30s; zero keeps inventory)
  -sysfs-root string
        trusted Linux sysfs mount or offline fixture root (default "/sys")
```

## pd-jobset-provider-smoke

### Flags

No flags are printed by these invocations.

### Help output

```text
FAIL: PD JobSet actual-controller provider writer: disposable JobSet cluster and namespace opt-in required
```

## redfish-observe

### Flags

`-ca`, `-cdu`, `-chassis`, `-endpoint`, `-format`, `-password-file`, `-source`, `-ttl`, `-username`

### Help output

```text
Usage: redfish-observe [flags] (read-only; all identity and credential flags required)
  -ca string
        trusted BMC CA PEM file
  -cdu string
        configured Redfish cooling distribution unit ID (exclusive with -chassis)
  -chassis string
        configured Redfish chassis ID (exclusive with -cdu)
  -endpoint string
        BMC HTTPS origin
  -format string
        output format: json, or prometheus (CDU only) (default "json")
  -password-file string
        BMC password file, not a command-line secret
  -source string
        configured BMC source ID (not a host identity)
  -ttl duration
        maximum collection age (not sensor age) (default 30s)
  -username string
        read-only BMC username
```
