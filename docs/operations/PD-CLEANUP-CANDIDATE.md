# CCP PD cleanup worker candidate (unsigned Linux preview)

This is the independently installation-tested PD cleanup worker image and
Helm package, not the five-binary CCP native candidate, a signed release,
a registry publication, or a production readiness assertion.

## Download and verify before loading

In the source revision's successful **Kueue real-controller kind smoke**
workflow, download `ccp-pd-cleanup-candidate-<source-sha>-linux` from
Artifacts. The retention window is seven days. Extract the GitHub artifact
ZIP into an empty, operator-owned directory not writable by other users.
Keep those files unchanged between verification and installation. Obtain the expected full source SHA and the
`checksums_sha256` value independently from the successful
`pd_cleanup_candidate_delivery=PASS` CI log for that exact source revision.
Use the reviewed verifier from that same source checkout:

```sh
python3 -B /path/to/reviewed/ccp/scripts/pd-cleanup-candidate.py verify \
  --source <source-sha> --expect-checksums <checksums-sha256> /path/to/download
cd /path/to/download
sha256sum -c SHA256SUMS
```

The verifier checks the entire file set, each checksum, the Docker archive's
config digest and tag, platform, source label, runtime user/entrypoint, and
the Helm package's exact allowed member set. It does not run or extract image
contents. A coordinated replacement of the archive and its local checksums
is not detected without the independently obtained expected checksum.
These unsigned candidate checks are not a signature or provenance attestation.

After verification, on an authorized Linux Docker host with matching
architecture and no existing image with the candidate tag:

```sh
docker load --input cleanup-image.tar
# Substitute the exact image_tag from BUILD-INFO.json:
docker image inspect --format '{{.Id}}' <image-tag>
docker run --rm --network none <image-tag> --version
```

Compare the image ID with `image_config_id` (Docker config SHA-256, **not**
an OCI registry manifest digest) and the version with the full source SHA,
build timestamp 1970-01-01T00:00:00Z. The archive SHA-256 covers the saved
image bytes; the Helm package and inventory have their own digests.
The producer binds the copied image and chart directly to the digests
captured before disposable acceptance, rather than certifying a later
rebuild or replacement. A failed copy or digest check does not leave a
completed candidate; the manifest is written last. An interrupted process
may leave an incomplete private directory, which must not be uploaded or
installed.
`SBOM.cdx.json` is CycloneDX 1.6, derived from linked modules and the exact
Go binary extracted from this image, with checksums checked against go.sum.
The workflow reloads the same image archive, independently regenerates the
SBOM and scans that binary with the pinned Go vulnerability gate.
The inventory is intentionally incomplete: it does not enumerate or scan
base image/OS packages, or constitute legal clearance.

## Install with the control plane

1. Obtain the separate `ccp-candidate-<source-sha>-linux` native bundle from
   the successful **CLI Product Smoke** workflow at the same source SHA.
   Follow its README and verify the existing archive and numbered migration
   checksums. Provision PostgreSQL 16+ and the control plane under a reviewed
   DBA identity. Do not give that identity to the worker.
2. Use the matching reviewed source checkout and [worker operation guide](PD-CLEANUP-WORKER.md)
   for independently provisioning the exact PD cleanup journal login and the
   separate restricted UID-binding login. The worker does not install SQL,
   accept cleanup, activate JobSets, or grant release authority.
3. Import the validated image into your authorized cluster or registry.
   For registry deployment, use the digest actually returned by the registry,
   not the Docker config ID, as the pinned tag/digest in values.
   On a disposable local cluster, preload the validated image on its nodes
   and use the exact `image_tag` with `imagePullPolicy: Never`.
4. In the intended namespace create two distinct externally managed Secrets,
   each with the single `dsn` key, from protected files. No passwords should
   enter Helm values, command arguments or logs. Provision the Kubernetes
   JobSet and trusted scope according to the reviewed control-plane workflow.
   Use authenticated TLS for remote production PostgreSQL.
5. Review the chart values with `helm show values cleanup-chart.tgz`.
   Provide all exact scope fields; start with `replicas: 0` and verify the
   name-scoped ServiceAccount permissions before enabling one replica.

Example operator values with placeholders (never deploy them as-is):

```yaml
image: registry.example.invalid/ccp-pd-cleanup:reviewed-sha
imagePullPolicy: IfNotPresent
replicas: 0
journalSecret: pd-cleanup-journal
bindingSecret: pd-cleanup-binding
scope:
  tenantID: example-tenant
  projectID: example-project
  ownerService: example-owner
  ownerResourceType: workload
  ownerResourceID: example-workload
  providerID: example-provider
  poolID: example-pool
  workerID: example-worker
  jobSetName: example-jobset
  localQueue: example-queue
  resourceClaimTemplateName: example-claim
leaseTTL: 30s
sweepInterval: 1s
```

With the authorized Kubernetes context, namespace, and identities confirmed:

```sh
helm install pd-cleanup cleanup-chart.tgz -n <namespace> -f worker-values.yaml
# Inspect RBAC before starting the worker. Verify unauthorized resource access
# is denied. Modify trusted values to replicas: 1, then:
helm upgrade pd-cleanup cleanup-chart.tgz -n <namespace> -f worker-values.yaml
kubectl -n <namespace> logs deploy/pd-cleanup
```

Check structured startup and event logs against the canonical operation journal.
Pod availability alone is not database or cleanup readiness evidence.
For planned pause, upgrade to replicas 0; resume with replicas 1 and a unique
worker identity. On crash, allow the durable lease to expire; never fabricate
an ACK or delete a successor resource artificially. Rotate database credentials
under DBA control, then restart the pod; projected API tokens rotate naturally.
Uninstall with the exact release name/context only when authorized; independently
managed Secrets, database journal, and JobSets are not owned by the chart.

The disposable CI tests actual JobSet DELETE, container exit 137, a new Pod
recovering after natural lease expiry, exit 0, same-name successor preservation,
and chart uninstall with external Secret preservation. No physical GPU release,
device unprepare, cost finalization or production readiness is proven.
