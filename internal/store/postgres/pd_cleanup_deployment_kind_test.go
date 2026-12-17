package postgres

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const pdCleanupRelease = "ccp-pd-cleanup-deployed"

// Disposable fixture administration only. The worker receives neither these
// commands nor the admin identity; its Pod uses the shipped Helm resources.
type pdCleanupDeployment struct {
	t                     *testing.T
	ns, valuesPath, chart string
	values                map[string]any
	installed             bool
}

func (d *pdCleanupDeployment) helm(ctx context.Context, args ...string) {
	d.t.Helper()
	args = append(args, "--namespace", d.ns)
	out, err := exec.CommandContext(ctx, "helm", args...).CombinedOutput()
	if err != nil {
		d.t.Fatalf("disposable helm %s: %v: %s", args[0], err, out)
	}
}
func (d *pdCleanupDeployment) writeValues() {
	d.t.Helper()
	raw, err := json.Marshal(d.values)
	if err != nil || os.WriteFile(d.valuesPath, raw, 0600) != nil {
		d.t.Fatal("cannot write non-secret deployment values")
	}
}
func (d *pdCleanupDeployment) upgrade(ctx context.Context, replicas int, worker string) {
	d.t.Helper()
	d.values["replicas"] = replicas
	d.values["scope"].(map[string]any)["workerID"] = worker
	d.writeValues()
	d.helm(ctx, "upgrade", pdCleanupRelease, d.chart, "-f", d.valuesPath)
}

func newPDCleanupDeployment(t *testing.T, ctx context.Context, owner PDIntentOwner, worker, providerID, poolID, journalDSN string) *pdCleanupDeployment {
	t.Helper()
	ns := os.Getenv("CCP_PD_KIND_NAMESPACE")
	target := os.Getenv("CCP_PD_KIND_JOBSET_NAME")
	host := os.Getenv("CCP_PD_KIND_POD_PG_HOST")
	if net.ParseIP(host) == nil {
		t.Fatal("missing disposable container-network PostgreSQL address")
	}
	chart := os.Getenv("CCP_PD_KIND_CLEANUP_CHART")
	if !filepath.IsAbs(chart) || !strings.HasSuffix(chart, ".tgz") {
		t.Fatal("requires the actual packaged Helm chart")
	}
	if info, err := os.Stat(chart); err != nil || !info.Mode().IsRegular() {
		t.Fatal("packaged Helm chart missing")
	}
	dir := t.TempDir()
	d := &pdCleanupDeployment{t: t, ns: ns, chart: chart, valuesPath: filepath.Join(dir, "values.json"), values: map[string]any{
		"image": os.Getenv("CCP_PD_KIND_CLEANUP_IMAGE"), "imagePullPolicy": "Never", "replicas": 0,
		"journalSecret": pdCleanupRelease + "-journal", "bindingSecret": pdCleanupRelease + "-binding",
		"scope": map[string]any{
			"tenantID": owner.TenantID, "projectID": owner.ProjectID,
			"ownerService": owner.Service, "ownerResourceType": owner.ResourceType, "ownerResourceID": owner.ResourceID,
			"workerID": worker, "providerID": providerID, "poolID": poolID,
			"jobSetName": target, "localQueue": ns, "resourceClaimTemplateName": "pd-gpu",
		},
		// Leave time for the fixture administrator to observe ACK and crash
		// the real container before its unexpired lease becomes eligible.
		"leaseTTL": "30s", "sweepInterval": "200ms",
	}}
	// Only the transport address changes: credentials and database are the
	// same independently attested restricted logins used by host probes.
	for key, dsn := range map[string]string{"journal": journalDSN, "binding": os.Getenv("CCP_PD_KIND_BINDING_DSN")} {
		u, err := url.Parse(dsn)
		if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" {
			t.Fatal("requires explicit disposable loopback DSN")
		}
		u.Host = net.JoinHostPort(host, "5432")
		path := filepath.Join(dir, key+".dsn")
		if err := os.WriteFile(path, []byte(u.String()), 0600); err != nil {
			t.Fatal("cannot write restricted credential file")
		}
		pdFaultKubectl(t, ctx, nil, "-n", ns, "create", "secret", "generic", pdCleanupRelease+"-"+key, "--from-file=dsn="+path)
	}
	d.writeValues()
	for _, invalid := range []string{"replicas=2", "journalSecret=" + pdCleanupRelease + "-binding", "scope.jobSetName=", "image=ccp-pd-cleanup:latest"} {
		cmd := exec.CommandContext(ctx, "helm", "template", pdCleanupRelease, d.chart, "-n", ns, "-f", d.valuesPath, "--set", invalid)
		if err := cmd.Run(); err == nil {
			t.Fatalf("unsafe chart input rendered: %s", invalid)
		}
	}
	d.helm(ctx, "install", pdCleanupRelease, d.chart, "-f", d.valuesPath)
	d.installed = true
	t.Cleanup(func() {
		if d.installed {
			c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			d.helm(c, "uninstall", pdCleanupRelease, "--wait", "--timeout", "25s")
		}
	})
	d.assertRBAC(ctx, target)
	if len(d.pods(ctx)) != 0 {
		t.Fatal("zero-replica release started a worker")
	}
	d.upgrade(ctx, 1, worker)
	return d
}

func (d *pdCleanupDeployment) assertRBAC(ctx context.Context, target string) {
	d.t.Helper()
	auth := func(want, verb, resource, ns string) {
		d.t.Helper()
		cmd := exec.CommandContext(ctx, "kubectl", "auth", "can-i", verb, resource, "-n", ns,
			"--as=system:serviceaccount:"+d.ns+":"+pdCleanupRelease,
			"--as-group=system:serviceaccounts", "--as-group=system:serviceaccounts:"+d.ns, "--as-group=system:authenticated")
		out, err := cmd.Output()
		if strings.TrimSpace(string(out)) != want || (want == "yes" && err != nil) {
			d.t.Fatalf("deployed account %s %s in %s: expected %s", verb, resource, ns, want)
		}
	}
	r := "jobsets.jobset.x-k8s.io"
	for _, verb := range []string{"get", "delete"} {
		auth("yes", verb, r+"/"+target, d.ns)
		auth("no", verb, r+"/ccp-pd-unrelated", d.ns)
		auth("no", verb, r+"/"+target, "default")
	}
	for _, verb := range []string{"create", "list", "watch", "deletecollection"} {
		auth("no", verb, r, d.ns)
	}
	for _, verb := range []string{"patch", "update"} {
		auth("no", verb, r+"/"+target, d.ns)
	}
	for _, key := range []string{"journal", "binding"} {
		auth("no", "get", "secrets/"+pdCleanupRelease+"-"+key, d.ns)
	}
	for _, r := range []string{"secrets", "pods", "deployments", "configmaps"} {
		auth("no", "get", r, d.ns)
		auth("no", "list", r, d.ns)
	}
}

type pdCleanupTermination struct {
	ExitCode    int
	ContainerID string
}

type pdCleanupContainerState struct {
	Running    *struct{}
	Terminated *pdCleanupTermination
}

type pdCleanupContainerStatus struct {
	Name, ContainerID string
	State, LastState  pdCleanupContainerState
}

type pdCleanupPod struct {
	Metadata struct{ Name, UID string }
	Spec     struct {
		NodeName, ServiceAccountName string
		AutomountServiceAccountToken *bool
		SecurityContext              struct {
			RunAsNonRoot                   bool
			RunAsUser, RunAsGroup, FSGroup int
			SeccompProfile                 struct{ Type string }
		}
		Containers []struct {
			Name, Image     string
			SecurityContext struct {
				AllowPrivilegeEscalation *bool
				ReadOnlyRootFilesystem   bool
				Capabilities             struct{ Drop []string }
			}
		}
	}
	Status struct {
		ContainerStatuses []pdCleanupContainerStatus
	}
}

// A log can become visible before the Pod status contains the runtime ID.
// Only a currently running, fully identified worker is a valid CRI target.
func cleanupRuntimeID(p pdCleanupPod) (string, bool) {
	if p.Metadata.Name == "" || p.Metadata.UID == "" || len(p.Status.ContainerStatuses) != 1 {
		return "", false
	}
	s := p.Status.ContainerStatuses[0]
	raw, ok := strings.CutPrefix(s.ContainerID, "containerd://")
	if s.Name != "worker" || s.State.Running == nil || s.State.Terminated != nil || !ok || len(raw) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(raw); err != nil {
		return "", false
	}
	return raw, true
}

func sameCleanupRuntime(before, after pdCleanupPod) bool {
	a, aOK := cleanupRuntimeID(before)
	b, bOK := cleanupRuntimeID(after)
	return aOK && bOK && a == b && before.Metadata.Name == after.Metadata.Name && before.Metadata.UID == after.Metadata.UID
}

func TestPDCleanupRuntimeIdentity(t *testing.T) {
	decode := func(uid, id, state string) pdCleanupPod {
		t.Helper()
		var p pdCleanupPod
		raw := fmt.Sprintf(`{"metadata":{"uid":%q,"name":"worker-pod"},"status":{"containerStatuses":[{"name":"worker","containerID":%q,"state":%s}]}}`, uid, id, state)
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	id := "containerd://" + strings.Repeat("ab", 32)
	running := `{"running":{"startedAt":"2026-12-05T00:00:00Z"}}`
	stable := decode("pod-uid", id, running)
	if got, ok := cleanupRuntimeID(stable); !ok || got != strings.Repeat("ab", 32) || !sameCleanupRuntime(stable, stable) {
		t.Fatal("stable live container identity rejected")
	}
	for _, tc := range []struct {
		name, uid, id, state string
	}{
		{"log precedes container ID", "pod-uid", "", running},
		{"waiting", "pod-uid", id, `{"waiting":{"reason":"ContainerCreating"}}`},
		{"terminated", "pod-uid", id, `{"terminated":{"exitCode":0}}`},
		{"malformed ID", "pod-uid", "containerd://" + strings.Repeat("zz", 32), running},
		{"replacement container", "pod-uid", "containerd://" + strings.Repeat("cd", 32), running},
		{"replacement Pod", "new-pod-uid", id, running},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := decode(tc.uid, tc.id, tc.state)
			if sameCleanupRuntime(stable, other) || sameCleanupRuntime(other, stable) {
				t.Fatal("unstable runtime identity accepted")
			}
		})
	}
}

func (d *pdCleanupDeployment) pods(ctx context.Context) []pdCleanupPod {
	d.t.Helper()
	raw := pdFaultKubectl(d.t, ctx, nil, "-n", d.ns, "get", "pods", "-l", "app.kubernetes.io/instance="+pdCleanupRelease, "-o", "json")
	var list struct{ Items []pdCleanupPod }
	if json.Unmarshal(raw, &list) != nil {
		d.t.Fatal("could not decode actual Deployment Pods")
	}
	return list.Items
}
func (d *pdCleanupDeployment) logs(ctx context.Context, pod string, previous bool) string {
	args := []string{"-n", d.ns, "logs", pod, "-c", "worker"}
	if previous {
		args = append(args, "--previous")
	}
	raw, _ := exec.CommandContext(ctx, "kubectl", args...).Output()
	return string(raw)
}
func cleanupLog(raw, message, eventID, status string) bool {
	for _, line := range strings.Split(raw, "\n") {
		var r struct {
			Message string `json:"msg"`
			EventID string `json:"event_id"`
			Status  string `json:"status"`
		}
		if json.Unmarshal([]byte(line), &r) == nil && r.Message == message && r.EventID == eventID && r.Status == status {
			return true
		}
	}
	return false
}

func (d *pdCleanupDeployment) assertPod(p pdCleanupPod) {
	d.t.Helper()
	s := p.Spec
	if s.NodeName != "ccp-kueue-smoke-control-plane" || s.ServiceAccountName != pdCleanupRelease ||
		s.AutomountServiceAccountToken == nil || *s.AutomountServiceAccountToken ||
		!s.SecurityContext.RunAsNonRoot || s.SecurityContext.RunAsUser != 65532 || s.SecurityContext.RunAsGroup != 65532 ||
		s.SecurityContext.FSGroup != 65532 || s.SecurityContext.SeccompProfile.Type != "RuntimeDefault" || len(s.Containers) != 1 {
		d.t.Fatal("unexpected deployed Pod identity or security context")
	}
	c := s.Containers[0]
	if c.Name != "worker" || c.Image != os.Getenv("CCP_PD_KIND_CLEANUP_IMAGE") ||
		c.SecurityContext.AllowPrivilegeEscalation == nil || *c.SecurityContext.AllowPrivilegeEscalation ||
		!c.SecurityContext.ReadOnlyRootFilesystem || fmt.Sprint(c.SecurityContext.Capabilities.Drop) != "[ALL]" {
		d.t.Fatal("unexpected worker container security context")
	}
}
func (d *pdCleanupDeployment) awaitEvent(ctx context.Context, eventID, status string) pdCleanupPod {
	d.t.Helper()
	var last string
	for {
		pods := d.pods(ctx)
		if len(pods) > 1 {
			d.t.Fatal("more than one exact-scope worker Pod")
		}
		if len(pods) == 1 {
			p := pods[0]
			if _, ok := cleanupRuntimeID(p); ok {
				last = d.logs(ctx, p.Metadata.Name, false)
				if cleanupLog(last, "pd_cleanup_event", eventID, status) {
					// Bracket the log read with exact Pod UID and running
					// container ID observations; retry on replacement or lag.
					current := d.pods(ctx)
					if len(current) > 1 {
						d.t.Fatal("more than one exact-scope worker Pod")
					}
					if len(current) == 1 && sameCleanupRuntime(p, current[0]) {
						d.assertPod(current[0])
						return current[0]
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			d.t.Fatalf("deployed worker did not report %s; last sanitized worker log: %s", status, last)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// crictl is fixture-admin only and used exclusively on this invocation's
// disposable control-plane container. Verify the original container's actual
// termination code rather than treating a Pod deletion as proof of SIGKILL.
func (d *pdCleanupDeployment) stopContainer(ctx context.Context, p pdCleanupPod, timeout, exit int) {
	d.t.Helper()
	d.assertPod(p)
	rawID, ok := cleanupRuntimeID(p)
	if !ok {
		d.t.Fatal("missing actual disposable container ID")
	}
	id := p.Status.ContainerStatuses[0].ContainerID
	if out, err := exec.CommandContext(ctx, "docker", "exec", p.Spec.NodeName, "crictl", "stop", fmt.Sprintf("--timeout=%d", timeout), rawID).CombinedOutput(); err != nil {
		d.t.Fatalf("fixture CRI stop failed: %v: %s", err, out)
	}
	for {
		pods := d.pods(ctx)
		for _, q := range pods {
			if q.Metadata.UID != p.Metadata.UID || len(q.Status.ContainerStatuses) != 1 {
				continue
			}
			s := q.Status.ContainerStatuses[0]
			for _, term := range []*pdCleanupTermination{s.State.Terminated, s.LastState.Terminated} {
				if term != nil && term.ContainerID == id {
					if term.ExitCode != exit {
						d.t.Fatalf("worker container exit=%d want=%d", term.ExitCode, exit)
					}
					if exit == 0 {
						// Pod-level current/previous logs can switch to a replacement
						// container while kubelet publishes termination status. Require
						// the marker from the same CRI ID whose exit code was verified.
						d.awaitRuntimeStopMarker(ctx, p.Spec.NodeName, rawID)
					}
					return
				}
			}
		}
		select {
		case <-ctx.Done():
			d.t.Fatal("original container termination was not observed")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Use the same disposable fixture-admin CRI boundary as stopContainer. A
// delayed log flush is allowed, but neither a different container's marker nor
// an exit code without the original container's marker satisfies the gate.
func (d *pdCleanupDeployment) awaitRuntimeStopMarker(ctx context.Context, node, rawID string) {
	d.t.Helper()
	logCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		raw, err := exec.CommandContext(logCtx, "docker", "exec", node, "crictl", "logs", rawID).Output()
		if err == nil && cleanupLog(string(raw), "pd_cleanup_worker_stopped", "", "") {
			return
		}
		select {
		case <-logCtx.Done():
			d.t.Fatal("original container exit omitted graceful stop marker in exact CRI logs")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (d *pdCleanupDeployment) pause(ctx context.Context, worker string) {
	d.t.Helper()
	d.upgrade(ctx, 0, worker)
	for {
		if len(d.pods(ctx)) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			d.t.Fatal("Deployment did not scale to zero")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
func (d *pdCleanupDeployment) uninstall(ctx context.Context) {
	d.t.Helper()
	d.helm(ctx, "uninstall", pdCleanupRelease, "--wait", "--timeout", "30s")
	d.installed = false
	for _, resource := range []string{"deployment", "serviceaccount", "role", "rolebinding", "configmap"} {
		if got := pdFaultKubectl(d.t, ctx, nil, "-n", d.ns, "get", resource, pdCleanupRelease, "--ignore-not-found", "-o", "name"); len(strings.TrimSpace(string(got))) != 0 {
			d.t.Fatalf("chart %s survived uninstall", resource)
		}
	}
	for _, key := range []string{"journal", "binding"} {
		pdFaultKubectl(d.t, ctx, nil, "-n", d.ns, "get", "secret", pdCleanupRelease+"-"+key, "-o", "name")
	}
}
