package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/avaargsh/compute-control-panel/internal/operation"
	"github.com/avaargsh/compute-control-panel/internal/workloadintent"
	"net/http"
	"reflect"
	"strconv"
	"strings"
)

// NativeBatchAdmission identifies separately provisioned Kubernetes identities.
// The writer is namespace-local. Only the dedicated Kueue controller may
// change suspension; Pods must be created by the configured Job controller.
type NativeBatchAdmission struct {
	Writer, KueueController, JobController string
}

type nativeAdmissionObject struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   map[string]string `json:"metadata"`
	Spec       map[string]any    `json:"spec"`
}

func validAdmissionSA(subject string) bool {
	prefix := "system:serviceaccount:"
	if !strings.HasPrefix(subject, prefix) {
		return false
	}
	ns, sa, ok := strings.Cut(strings.TrimPrefix(subject, prefix), ":")
	return ok && validKubeName(ns) && validKubeName(sa)
}

func nativeAdmissionObjects(class JobPreviewPolicy, ids NativeBatchAdmission) ([]nativeAdmissionObject, error) {
	digest, err := BoundedBatchCapabilityDigest(class)
	if err != nil || !validAdmissionSA(ids.Writer) || !validAdmissionSA(ids.KueueController) || !validAdmissionSA(ids.JobController) ||
		!strings.HasPrefix(ids.Writer, "system:serviceaccount:"+class.Route.Namespace+":") || ids.Writer == ids.KueueController || ids.Writer == ids.JobController || ids.KueueController == ids.JobController || ids.Writer == "system:serviceaccount:"+class.Route.Namespace+":"+class.ServiceAccount {
		return nil, ErrJobPreviewUnavailable
	}
	suffix := strings.TrimPrefix(digest, "sha256:")[:24]
	cpu := strconv.FormatInt(class.MaxCPUMilli, 10) + "m"
	mem := strconv.FormatInt(class.MaxMemoryBytes, 10)
	q := strconv.Quote
	// CEL runs after mutation, before persistence. Jobs and Pods are checked
	// separately: a Pod admission mutation is not covered by the Job rule.
	demand := []string{
		"size(variables.p.containers) == 1",
		"variables.c.name == 'ccp-preview' && variables.c.image == " + q(class.Image),
		"has(variables.c.resources.requests) && has(variables.c.resources.limits) && variables.c.resources.requests == variables.c.resources.limits",
		"'cpu' in variables.c.resources.requests && 'memory' in variables.c.resources.requests",
		"quantity(string(variables.c.resources.requests['cpu'])).compareTo(quantity('0')) > 0 && quantity(string(variables.c.resources.requests['cpu'])).compareTo(quantity(" + q(cpu) + ")) <= 0",
		"quantity(string(variables.c.resources.requests['memory'])).compareTo(quantity('0')) > 0 && quantity(string(variables.c.resources.requests['memory'])).compareTo(quantity(" + q(mem) + ")) <= 0",
	}
	if class.Accelerator == nil {
		demand = append(demand, "size(variables.c.resources.requests) == 2")
	} else {
		key := q(class.Accelerator.ResourceName)
		demand = append(demand, "size(variables.c.resources.requests) == 3 && "+key+" in variables.c.resources.requests",
			"quantity(string(variables.c.resources.requests["+key+"])).compareTo(quantity('0')) > 0 && quantity(string(variables.c.resources.requests["+key+"])).compareTo(quantity("+q(strconv.Itoa(class.MaxAccelerators))+")) <= 0")
	}
	podRules := append(demand,
		"variables.p.restartPolicy == 'Never' && variables.p.serviceAccountName == "+q(class.ServiceAccount)+" && has(variables.p.automountServiceAccountToken) && !variables.p.automountServiceAccountToken",
		"has(variables.c.securityContext) && variables.c.securityContext.runAsNonRoot == true && variables.c.securityContext.allowPrivilegeEscalation == false",
		"has(variables.c.securityContext.capabilities) && variables.c.securityContext.capabilities.drop == ['ALL'] && (!has(variables.c.securityContext.capabilities.add) || size(variables.c.securityContext.capabilities.add) == 0)",
		"has(variables.c.securityContext.seccompProfile) && variables.c.securityContext.seccompProfile.type == 'RuntimeDefault'",
		"!has(variables.c.securityContext.privileged) || !variables.c.securityContext.privileged",
		"(!has(variables.p.hostNetwork) || !variables.p.hostNetwork) && (!has(variables.p.hostPID) || !variables.p.hostPID) && (!has(variables.p.hostIPC) || !variables.p.hostIPC)",
		"(!has(variables.p.nodeName) || variables.p.nodeName == '') && (!has(variables.p.schedulerName) || variables.p.schedulerName == 'default-scheduler')",
	)
	// Both Job and Pod must retain the administrator's exact placement,
	// including when a mutating webhook or Kueue has changed the object.
	if len(class.FlavorNodeLabels) == 0 {
		podRules = append(podRules, "!has(variables.p.nodeSelector) || size(variables.p.nodeSelector) == 0")
	} else {
		placement, _ := flavorPlacementLabels(class.FlavorNodeLabels)
		podRules = append(podRules, "has(variables.p.nodeSelector) && variables.p.nodeSelector == "+placement)
	}
	podRules = append(podRules, "!has(variables.p.affinity)")
	for _, field := range []string{"volumes", "initContainers", "ephemeralContainers", "resourceClaims", "hostAliases"} {
		podRules = append(podRules, fmt.Sprintf("!has(variables.p.%s) || size(variables.p.%s) == 0", field, field))
	}
	for _, field := range []string{"command", "args", "env", "envFrom", "volumeMounts", "volumeDevices", "ports"} {
		podRules = append(podRules, fmt.Sprintf("!has(variables.c.%s) || size(variables.c.%s) == 0", field, field))
	}
	for _, field := range []string{"lifecycle", "livenessProbe", "readinessProbe", "startupProbe"} {
		podRules = append(podRules, "!has(variables.c."+field+")")
	}
	for _, field := range []string{"runtimeClassName", "overhead", "resources", "shareProcessNamespace"} {
		podRules = append(podRules, "!has(variables.p."+field+")")
	}
	makePolicy := func(kind, resource, podExpr string, rules []string) (nativeAdmissionObject, nativeAdmissionObject) {
		name := "ccp-native-" + kind + "-" + suffix
		scope := map[string]any{"matchPolicy": "Equivalent", "namespaceSelector": map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": class.Route.Namespace}}, "objectSelector": map[string]any{}, "resourceRules": []any{map[string]any{"apiGroups": []string{map[string]string{"jobs": "batch", "pods": ""}[resource]}, "apiVersions": []string{"v1"}, "operations": []string{"CREATE", "UPDATE"}, "resources": []string{resource}, "scope": "Namespaced"}}}
		vs := []any{}
		for _, r := range rules {
			vs = append(vs, map[string]string{"expression": r, "message": "native batch class admission denied"})
		}
		p := nativeAdmissionObject{"admissionregistration.k8s.io/v1", "ValidatingAdmissionPolicy", map[string]string{"name": name}, map[string]any{
			"failurePolicy": "Fail", "matchConstraints": scope, "variables": []any{map[string]string{"name": "p", "expression": podExpr}, map[string]string{"name": "c", "expression": "variables.p.containers[0]"}}, "validations": vs}}
		b := nativeAdmissionObject{"admissionregistration.k8s.io/v1", "ValidatingAdmissionPolicyBinding", map[string]string{"name": name}, map[string]any{"policyName": name, "validationActions": []string{"Deny"}}}
		return p, b
	}
	namespaceRule := "namespaceObject.metadata.name == " + q(class.Route.Namespace)
	jobRules := append([]string{namespaceRule,
		"request.operation != 'CREATE' || (request.userInfo.username == " + q(ids.Writer) + " && object.spec.suspend == true)",
		"request.operation != 'UPDATE' || object.spec.suspend == oldObject.spec.suspend || request.userInfo.username == " + q(ids.KueueController),
		"object.spec.parallelism == 1 && object.spec.completions == 1 && object.spec.backoffLimit == 0 && has(object.spec.activeDeadlineSeconds) && object.spec.activeDeadlineSeconds > 0 && object.spec.activeDeadlineSeconds <= " + strconv.Itoa(class.MaxDurationSeconds),
		"has(object.metadata.annotations) && object.metadata.annotations['compute-control-panel.io/batch-class-digest'] == " + q(digest) + " && object.metadata.annotations['compute-control-panel.io/batch-class'] == " + q(class.ClassID) + " && object.metadata.annotations['compute-control-panel.io/batch-class-revision'] == " + q(class.ClassRevision),
		"has(object.metadata.labels) && object.metadata.labels['kueue.x-k8s.io/queue-name'] == " + q(class.Route.LocalQueueName),
		"request.operation != 'UPDATE' || (object.spec.template.spec.containers == oldObject.spec.template.spec.containers && object.spec.activeDeadlineSeconds == oldObject.spec.activeDeadlineSeconds)",
		"!has(variables.p.tolerations) || size(variables.p.tolerations) == 0",
	}, podRules...)
	// Pod UPDATE must allow Kubernetes status/binding activity; class checks
	// apply to CREATE, and to ordinary updates except the scheduler node
	// binding (pods/binding is not matched). Existing Pods cannot change
	// command/image/resources through this policy.
	podCreateRules := append([]string{namespaceRule,
		"request.operation != 'CREATE' || (request.userInfo.username == " + q(ids.JobController) + " && has(object.metadata.ownerReferences) && object.metadata.ownerReferences.exists(r, r.apiVersion == 'batch/v1' && r.kind == 'Job' && has(r.controller) && r.controller))",
		"request.operation != 'UPDATE' || object.spec.containers == oldObject.spec.containers",
	}, podRules...)
	jp, jb := makePolicy("job", "jobs", "object.spec.template.spec", jobRules)
	pp, pb := makePolicy("pod", "pods", "object.spec", podCreateRules)
	// Pod binding updates are outside the resource match; a later regular
	// update can contain an existing assigned node. Do not require it empty
	// after creation: Kubernetes itself owns the binding.
	vs := pp.Spec["validations"].([]any)
	for _, x := range vs {
		m := x.(map[string]string)
		if strings.Contains(m["expression"], "variables.p.nodeName") {
			m["expression"] = "request.operation != 'CREATE' || (" + m["expression"] + ")"
		}
	}
	return []nativeAdmissionObject{jp, jb, pp, pb}, nil
}

// NativeBatchAdmissionManifest prints objects only. A separate administrator
// must install them into the dedicated pinned namespace before service start.
func NativeBatchAdmissionManifest(class JobPreviewPolicy, ids NativeBatchAdmission) ([]byte, error) {
	objs, err := nativeAdmissionObjects(class, ids)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(map[string]any{"apiVersion": "v1", "kind": "List", "items": objs}, "", "  ")
}

// CheckNativeBatchAdmission compares the exact live policy/binding specs.
// These are owned by the cluster administrator, not the Job writer, and the
// observer has only named GET privileges. A missing or changed binding denies
// effects. This observation is not atomic with subsequent API admission.
func (c *KueueV1Beta2QueueCandidate) CheckNativeBatchAdmission(ctx context.Context, class JobPreviewPolicy, ids NativeBatchAdmission) error {
	if c == nil || c.reader == nil {
		return ErrJobPreviewUnavailable
	}
	objs, err := nativeAdmissionObjects(class, ids)
	if err != nil {
		return err
	}
	for _, want := range objs {
		resource := "validatingadmissionpolicies"
		if want.Kind == "ValidatingAdmissionPolicyBinding" {
			resource = "validatingadmissionpolicybindings"
		}
		var got struct {
			APIVersion string          `json:"apiVersion"`
			Kind       string          `json:"kind"`
			Metadata   kubeMeta        `json:"metadata"`
			Spec       json.RawMessage `json:"spec"`
			Status     struct {
				TypeChecking *struct {
					ExpressionWarnings []json.RawMessage `json:"expressionWarnings"`
				} `json:"typeChecking"`
			} `json:"status"`
		}
		if err := c.reader.read(ctx, "/apis/admissionregistration.k8s.io/v1/"+resource+"/"+want.Metadata["name"], &got); err != nil {
			return ErrJobPreviewUnavailable
		}
		if got.APIVersion != want.APIVersion || got.Kind != want.Kind || got.Metadata.Name != want.Metadata["name"] || !acceptableJobUID(got.Metadata.UID) || got.Metadata.DeletionTimestamp != "" || !validPinnedQueueUID(got.Metadata.ResourceVersion) {
			return ErrJobPreviewUnavailable
		}
		expected, _ := json.Marshal(want.Spec)
		a, ok := jsonObject(expected)
		b, ok2 := jsonObject(got.Spec)
		if !ok || !ok2 || !reflect.DeepEqual(a, b) {
			return ErrJobPreviewUnavailable
		}
		// The status controller is absent in control-plane-only envtest.
		// Exact spec readback does not claim it was type-checked; the
		// mandatory server dry-run startup probe separately tests actual
		// Job admission. Any observed compiler warning still fails closed.
		if got.Kind == "ValidatingAdmissionPolicy" && (got.Status.TypeChecking != nil && len(got.Status.TypeChecking.ExpressionWarnings) != 0) {
			return ErrJobPreviewUnavailable
		}
	}
	return nil
}

// ProbeNativeBatchAdmission performs only server-side dry runs using the
// actual writer credential. The safe shape must be accepted and the same
// shape with an unauthorized image must be denied by the installed policy.
// This checks that the binding is active in the API admission path, not just
// present as a read-only resource. It never creates a Job or Pod.
func ProbeNativeBatchAdmission(ctx context.Context, apiURL, caPath, tokenPath string, class JobPreviewPolicy, route KueueQueueRouteObservation) error {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return ErrJobPreviewUnavailable
	}
	id := "probe-" + hex.EncodeToString(random[:])
	req := Request{OperationID: id, TenantID: class.TenantID, WorkloadID: id, ProviderID: class.ProviderID, IdempotencyKey: id, RequestDigest: "sha256:" + strings.Repeat("a", 64), DesiredGeneration: 1, Kind: operation.Create}
	intent := workloadintent.WorkloadCreateRequest{APIVersion: workloadintent.APIVersion, ProjectID: class.ProjectID, OwnerRef: workloadintent.WorkloadOwnerRef{Service: "compute-control-panel", ResourceType: "batch-task", ResourceID: id}, Resources: &workloadintent.WorkloadResourcesRequest{CPU: "0.001", Memory: "1Ki"}}
	if class.Accelerator != nil {
		intent.Resources.Accelerators = []workloadintent.WorkloadAcceleratorRequest{{Vendor: class.Accelerator.Vendor, Model: class.Accelerator.Model, Count: 1}}
	}
	digest, err := BoundedBatchCapabilityDigest(class)
	if err != nil {
		return err
	}
	b, err := PrepareBoundedBatchCandidate(req, intent, class.PoolID, digest, class, route)
	if err != nil {
		return err
	}
	client, closeIdle, err := newServiceAccountHTTPClient(caPath, tokenPath)
	if err != nil {
		return err
	}
	defer closeIdle()
	reader, err := newKubernetesObservationReaderForVersion(apiURL, client, KueueAPIV1Beta2)
	if err != nil {
		return err
	}
	wire := &KueueJobAdapter{namespace: class.Route.Namespace, apiURL: reader.apiURL, client: reader.client}
	path := wire.jobsPath() + "?dryRun=All&fieldValidation=Strict"
	code, raw, err := wire.exchange(ctx, http.MethodPost, path, b.body)
	if err != nil || code != http.StatusCreated || !b.exactBoundedBatchJob(raw, true) {
		return ErrJobPreviewUnavailable
	}
	var bad kueueBatchJob
	if json.Unmarshal(b.body, &bad) != nil {
		return ErrJobPreviewUnavailable
	}
	bad.Spec.Template.Spec.Containers[0].Image = "invalid.example/ccp-denied@sha256:" + strings.Repeat("b", 64)
	payload, err := json.Marshal(bad)
	if err != nil {
		return ErrJobPreviewUnavailable
	}
	code, raw, err = wire.exchange(ctx, http.MethodPost, path, payload)
	var status struct {
		Message string `json:"message"`
	}
	if err != nil || (code != http.StatusForbidden && code != http.StatusUnprocessableEntity) || json.Unmarshal(raw, &status) != nil || !strings.Contains(status.Message, "native batch class admission denied") {
		return ErrJobPreviewUnavailable
	}
	return nil
}

// CheckNativeBatchKubernetesRoles queries the virtual Kubernetes self-review
// APIs with the actual credentials. A writer that can alter admission policy,
// update Jobs or create Pods is rejected. The route observer cannot perform
// Job effects. No cluster objects or permissions are modified here.
func CheckNativeBatchKubernetesRoles(ctx context.Context, apiURL, caPath, writerTokenPath, routeTokenPath string, class JobPreviewPolicy, ids NativeBatchAdmission) error {
	namespace := class.Route.Namespace
	if writerTokenPath == routeTokenPath || !validKubeName(namespace) {
		return ErrJobPreviewUnavailable
	}
	open := func(path string) (*KueueJobAdapter, func(), error) {
		client, closeIdle, err := newServiceAccountHTTPClient(caPath, path)
		if err != nil {
			return nil, nil, err
		}
		r, err := newKubernetesObservationReaderForVersion(apiURL, client, KueueAPIV1Beta2)
		if err != nil {
			closeIdle()
			return nil, nil, err
		}
		return &KueueJobAdapter{namespace: namespace, apiURL: r.apiURL, client: r.client}, closeIdle, nil
	}
	writer, wclose, err := open(writerTokenPath)
	if err != nil {
		return err
	}
	defer wclose()
	route, rclose, err := open(routeTokenPath)
	if err != nil {
		return err
	}
	defer rclose()
	who := func(a *KueueJobAdapter) (string, error) {
		code, raw, err := a.exchange(ctx, http.MethodPost, "/apis/authentication.k8s.io/v1/selfsubjectreviews", []byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`))
		var v struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Status     struct {
				UserInfo struct {
					Username string `json:"username"`
				} `json:"userInfo"`
			} `json:"status"`
		}
		if err != nil || code != http.StatusCreated || json.Unmarshal(raw, &v) != nil || v.APIVersion != "authentication.k8s.io/v1" || v.Kind != "SelfSubjectReview" || v.Status.UserInfo.Username == "" {
			return "", ErrJobPreviewUnavailable
		}
		return v.Status.UserInfo.Username, nil
	}
	w, err := who(writer)
	if err != nil || w != ids.Writer {
		return ErrJobPreviewUnavailable
	}
	r, err := who(route)
	if err != nil || r == w || !validAdmissionSA(r) {
		return ErrJobPreviewUnavailable
	}
	type probe struct {
		a                         *KueueJobAdapter
		verb, group, resource, ns string
		allowed                   bool
		name                      string
	}
	tests := []probe{
		{writer, "create", "batch", "jobs", namespace, true, ""}, {writer, "get", "batch", "jobs", namespace, true, ""}, {writer, "delete", "batch", "jobs", namespace, true, ""},
		{writer, "list", "", "pods", namespace, true, ""}, {writer, "list", "kueue.x-k8s.io", "workloads", namespace, true, ""},
		{writer, "update", "batch", "jobs", namespace, false, ""}, {writer, "patch", "batch", "jobs", namespace, false, ""}, {writer, "deletecollection", "batch", "jobs", namespace, false, ""}, {writer, "create", "", "pods", namespace, false, ""},
		{route, "create", "batch", "jobs", namespace, false, ""}, {route, "delete", "batch", "jobs", namespace, false, ""}, {route, "update", "batch", "jobs", namespace, false, ""},
	}
	for _, a := range []*KueueJobAdapter{writer, route} {
		for _, res := range []string{"validatingadmissionpolicies", "validatingadmissionpolicybindings"} {
			for _, verb := range []string{"create", "update", "patch", "delete", "deletecollection"} {
				tests = append(tests, probe{a, verb, "admissionregistration.k8s.io", res, "", false, ""})
			}
		}
	}
	// A resourceNames-scoped grant can evade a collection-level SAR.
	// Explicitly test the exact currently pinned policy and binding names.
	objs, err := nativeAdmissionObjects(class, ids)
	if err != nil {
		return err
	}
	for _, a := range []*KueueJobAdapter{writer, route} {
		for _, o := range objs {
			res := "validatingadmissionpolicies"
			if o.Kind == "ValidatingAdmissionPolicyBinding" {
				res = "validatingadmissionpolicybindings"
			}
			for _, verb := range []string{"update", "patch", "delete"} {
				tests = append(tests, probe{a, verb, "admissionregistration.k8s.io", res, "", false, o.Metadata["name"]})
			}
		}
	}
	for _, p := range tests {
		req := map[string]any{"apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview", "spec": map[string]any{"resourceAttributes": map[string]string{"verb": p.verb, "group": p.group, "resource": p.resource, "namespace": p.ns, "name": p.name}}}
		body, _ := json.Marshal(req)
		code, raw, err := p.a.exchange(ctx, http.MethodPost, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", body)
		var v struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Status     struct {
				Allowed         *bool  `json:"allowed"`
				EvaluationError string `json:"evaluationError"`
			} `json:"status"`
		}
		if err != nil || code != http.StatusCreated || json.Unmarshal(raw, &v) != nil || v.APIVersion != "authorization.k8s.io/v1" || v.Kind != "SelfSubjectAccessReview" || v.Status.EvaluationError != "" || v.Status.Allowed == nil || *v.Status.Allowed != p.allowed {
			return ErrJobPreviewUnavailable
		}
	}
	return nil
}
