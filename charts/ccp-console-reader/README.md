# CCP Console reader Helm preview

This chart provisions only the Kubernetes identity needed by the existing
local HTTPS Console: a ServiceAccount, ClusterRole and ClusterRoleBinding
for **list core/v1 Nodes**. Nodes are cluster-scoped; this is not a
namespace-filtered Kubernetes Node view. The Console's configured application
scope remains separate. No workload, server, TLS material, token Secret,
GPU plugin or scheduler is installed. This chart is not a CCP release.

Use an authorized disposable cluster first. Confirm the selected context,
and use a dedicated namespace and approved administrator identity.

```bash
kubectl config current-context
helm lint charts/ccp-console-reader
helm template ccp-reader charts/ccp-console-reader --namespace ccp-preview
helm upgrade --install ccp-reader charts/ccp-console-reader \
  --namespace ccp-preview --create-namespace --atomic --wait
kubectl auth can-i list nodes \
  --as=system:serviceaccount:ccp-preview:ccp-reader-reader
kubectl auth can-i get secrets --all-namespaces \
  --as=system:serviceaccount:ccp-preview:ccp-reader-reader
```

Expected: yes for Node list, no for Secret access. Verify any additional
bindings created by the cluster administrator independently; this chart
cannot revoke unrelated grants. Token automount is disabled. Follow
[the local Console guide](../../docs/product/LIVE-CONSOLE-LOCAL-QUICKSTART.md)
to provision and store a short-lived token privately and to verify the API
CA, trusted scope and authenticated inventory. The account name for that
guide is `ccp-reader-reader` in `ccp-preview`. Never put token bytes into
Helm values, command logs or a Secret committed to Git.

To upgrade, use the same release and namespace with the independently
reviewed chart revision. To remove the chart-owned identity and grants:

```bash
helm uninstall ccp-reader --namespace ccp-preview --wait
```

The namespace may remain; do not delete unrelated resources. Stop the
local Console and revoke credentials according to cluster policy. A
different release/namespace owns different cluster role names. The chart
does not deploy the local loopback-only Console as a cluster service.
