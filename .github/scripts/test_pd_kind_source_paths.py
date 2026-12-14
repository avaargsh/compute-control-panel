"""Prevent PD source changes from silently skipping real JobSet/Kueue kind CI.

This tests workflow trigger selection, not physical GPU readiness. The JobSet
smoke remains a disposable simulated-DRA controller check.
"""

import fnmatch
import unittest
from pathlib import Path


WORKFLOW = Path(__file__).resolve().parents[1] / "workflows" / "kueue-kind-smoke.yml"
PD_SOURCE_PATHS = (
    "internal/pdstaging/stage.go",
    "cmd/compute-control-panel/node_nvidia_observation.go",
    "cmd/compute-control-panel/scoped_node_gpu_linux.go",
    "internal/gpuobservation/scoped_node_gpu.go",
    "internal/gpuobservation/scoped_node_gpu_linux_test.go",
    "internal/gpuobservation/node_nvidia_comparison.go",
    "internal/provider/podresources_identity.go",
    "internal/provider/podresources_identity_kind_linux_test.go",
    "internal/kubeinventory/reference_reader.go",
    "internal/provider/podresources_identity_dra_kind_linux_test.go",
    "internal/provider/podresources_identity_console_kind_linux_test.go",
    "cmd/ccp-console/main.go",
    "cmd/ccp-console/reference_source_linux.go",
    "cmd/ccp-console/reference_config.go",
    "cmd/ccp-console/reference_flags.go",
    "internal/provider/podresources_identity_installed_console_kind_linux_test.go",
    "internal/consoleauth/handler.go",
    "internal/httpapi/gpu_reference_read.go",
    "scripts/podresources_identity_kind_smoke.sh",
    "internal/provider/pd_jobset_adapter.go",
    "internal/provider/pd_jobset_delete.go",
    "internal/pdstaging/cleanup.go",
    "internal/pdstaging/cleanup_worker.go",
    "internal/store/postgres/pd_cleanup_dispatch.go",
    "internal/store/postgres/pd_cleanup_role.go",
    "internal/store/postgres/pd_cleanup_kind_role_test.go",
    "migrations/candidates/pd_cleanup_worker_role.sql",
    "internal/provider/pd_jobset_serviceaccount.go",
    "internal/store/postgres/pd_cleanup.go",
    "internal/store/postgres/pd_jobset_kind_cleanup_test.go",
    "internal/store/postgres/pd_staging_write_fence.go",
    "cmd/pd-jobset-provider-smoke/main.go",
    "cmd/ccp-pd-cleanup/main.go",
    "cmd/ccp-pd-cleanup/main_test.go",
    "internal/store/postgres/pd_cleanup_deployment_kind_test.go",
    "Dockerfile.pd-cleanup",
    "scripts/pd-cleanup-candidate.py",
    "scripts/test-pd-cleanup-candidate.py",
    "scripts/verify-pd-cleanup-candidate-ci.sh",
    "scripts/collect-candidate-sbom.py",
    "scripts/release-sbom-schema-ci.sh",
    "charts/ccp-pd-cleanup/templates/worker.yaml",
    "charts/ccp-pd-cleanup/values.yaml",
    "charts/ccp-pd-cleanup/Chart.yaml",
    ".dockerignore",
    "scripts/build-date.sh",
    "go.mod",
    "go.sum",
    "scripts/pd_jobset_provider_kind_smoke.sh",
    "scripts/pd_jobset_pg_kind_golden_smoke.sh",
    "internal/pdstaging/stage_kind_process_test.go",
)


def event_paths(text: str, event: str) -> list[str]:
    """Read only a top-level GitHub event's paths list; no YAML dependency."""
    inside_event = False
    inside_paths = False
    patterns = []
    for line in text.splitlines():
        if line.startswith("  ") and not line.startswith("    "):
            inside_event = line == f"  {event}:"
            inside_paths = False
            continue
        if not inside_event:
            continue
        if line == "    paths:":
            inside_paths = True
            continue
        if inside_paths:
            if line.startswith("      - "):
                patterns.append(line[8:].strip().strip("'\""))
            elif line.strip():
                inside_paths = False
    return patterns


class PDKueueKindSourceCoverageTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflow = WORKFLOW.read_text(encoding="utf-8")

    def test_pd_source_changes_run_controller_smoke_on_pr_and_main(self):
        pr = self.workflow.split("  pull_request:\n", 1)[1].split("  push:\n", 1)[0]
        branch_lines = [line.removeprefix("    branches: ") for line in pr.splitlines()
                        if line.startswith("    branches: ")]
        self.assertEqual(len(branch_lines), 1, "PR gate must declare its target branches")
        branches = branch_lines[0]
        self.assertTrue(branches.startswith("[") and branches.endswith("]"))
        self.assertIn("main", [part.strip().strip("'\"") for part in branches[1:-1].split(",")])
        self.assertFalse(event_paths(self.workflow, "pull_request"), "PR gate must always report")
        for event in ("push",):
            with self.subTest(event=event):
                patterns = event_paths(self.workflow, event)
                self.assertTrue(patterns, f"{event} must filter real paths")
                for path in PD_SOURCE_PATHS:
                    with self.subTest(event=event, source=path):
                        self.assertTrue(
                            any(fnmatch.fnmatchcase(path, pattern) for pattern in patterns),
                            f"{event} skips PD source {path}",
                        )

    def test_smoke_still_executes_real_disposable_kind_workflow(self):
        for required in (
            "ref: ${{ github.event.pull_request.head.sha || github.sha }}",
            "Assert exact PR/source checkout identity",
            "CCP_DISPOSABLE_KIND_SMOKE: '1'",
            "bash scripts/kueue_kind_smoke.sh",
            "bash -n scripts/pd_jobset_dra_kind_smoke.sh",
            "bash -n scripts/pd_jobset_activation_gate_kind_smoke.sh",
            "bash -n scripts/pd_jobset_provider_kind_smoke.sh",
            "bash -n scripts/pd_jobset_pg_kind_golden_smoke.sh",
        ):
            with self.subTest(required=required):
                self.assertIn(required, self.workflow)


    def test_provider_smoke_is_built_and_executed_after_activation_fixture(self):
        runner = WORKFLOW.parents[2] / "scripts" / "kueue_kind_smoke.sh"
        text = runner.read_text(encoding="utf-8")
        self.assertIn('go build -trimpath -o "$dir/pd-jobset-provider-smoke" ./cmd/pd-jobset-provider-smoke', text)
        self.assertIn("COPY pd-jobset-provider-smoke /pd-jobset-provider-smoke", text)
        self.assertGreater(text.index("bash scripts/pd_jobset_provider_kind_smoke.sh"),
                           text.index("bash scripts/pd_jobset_activation_gate_kind_smoke.sh"))
        self.assertGreater(text.index("bash scripts/pd_jobset_pg_kind_golden_smoke.sh"),
                           text.index("bash scripts/pd_jobset_provider_kind_smoke.sh"))

    def test_real_cleanup_is_required_after_canonical_staging(self):
        runner = WORKFLOW.parents[2] / "scripts" / "pd_jobset_pg_kind_golden_smoke.sh"
        source = runner.read_text(encoding="utf-8")
        for required in (
            'resourceNames: ["$jsname"]',
            'verbs: ["get", "delete"]',
            'create token ccp-pd-cleanup',
            'TestPDPostgresKubeJobSetCleanup$',
            'go build -trimpath -o "$tmp/ccp-pd-cleanup" ./cmd/ccp-pd-cleanup',
            'CCP_PD_KIND_CLEANUP_BINARY="$tmp/ccp-pd-cleanup"',
            'git archive "$revision" | docker build -f Dockerfile.pd-cleanup',
            'docker save -o "$tmp/cleanup-image.tar" "$cleanup_image"',
            'kind load image-archive "$tmp/cleanup-image.tar" --name ccp-kueue-smoke',
            'helm package charts/ccp-pd-cleanup',
            'CCP_PD_KIND_CLEANUP_CHART="$chart"',
            'python3 -B scripts/pd-cleanup-candidate.py create',
            'CCP_PD_KIND_CLEANUP_IMAGE="$cleanup_image"',
            '.kubernetes_deployment==($mode=="delete")',
            'kubernetes_deployment=true',
            '.installed_worker==($mode=="delete") and .graceful_shutdown==($mode=="delete")',
            'run_cleanup delete',
            'run_cleanup replay',
            'pd_pg_kube_inert_cleanup=PASS',
            'canonical_cleanup=true actual_cleanup_sigkill=true worker_sweep=true historical_recovery=true restricted_journal=true',
            '.cleanup_operation_status=="SUCCEEDED"',
            '[[ -s "$result_file" ]]',
        ):
            with self.subTest(required=required):
                self.assertIn(required, source)
        self.assertLess(source.index("TestPDPostgresKubeJobSetGolden$"),
                        source.index("run_cleanup delete"))
        self.assertLess(source.index("run_cleanup delete"),
                        source.index("run_cleanup replay"))

    def test_cleanup_artifact_is_tested_then_verified_then_uploaded(self):
        checkout = WORKFLOW.parents[2]
        deploy = (checkout / "internal/store/postgres/pd_cleanup_deployment_kind_test.go").read_text()
        self.assertIn('d.helm(ctx, "install", pdCleanupRelease, d.chart', deploy)
        self.assertIn('d.helm(ctx, "upgrade", pdCleanupRelease, d.chart', deploy)
        self.assertIn('os.Getenv("CCP_PD_KIND_CLEANUP_CHART")', deploy)
        self.assertLess(self.workflow.index("run: bash scripts/kueue_kind_smoke.sh"),
                        self.workflow.index("run: bash scripts/verify-pd-cleanup-candidate-ci.sh"))
        self.assertLess(self.workflow.index("run: bash scripts/verify-pd-cleanup-candidate-ci.sh"),
                        self.workflow.index("name: Store installation-validated PD cleanup candidate"))
        self.assertIn("if-no-files-found: error", self.workflow)
        self.assertIn("EXPECTED_CANDIDATE_CHECKSUMS: ${{ steps.kind-smoke.outputs.cleanup-checksums-sha256 }}", self.workflow)

    def test_installed_console_smoke_is_built_invoked_and_required(self):
        runner = WORKFLOW.parents[2] / "scripts" / "podresources_identity_kind_smoke.sh"
        source = runner.read_text(encoding="utf-8")
        for required in (
            'go build -o "$dir/ccp-console" ./cmd/ccp-console',
            "artifacts+=(ccp-console inventory.token)",
            'CCP_IDENTITY_CONSOLE="$stage/ccp-console"',
            "TestKindInstalledConsoleGPUReferences)",
            "^--- PASS: TestKindInstalledConsoleGPUReferences ",
            "installed_console_gpu_references=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true",
        ):
            with self.subTest(required=required):
                self.assertIn(required, source)
        self.assertLess(source.index('go build -o "$dir/ccp-console"'),
                        source.index('tar -C "$dir" -cf -'))

    def test_installed_react_reference_probe_is_required(self):
        runner = WORKFLOW.parents[2] / "scripts" / "podresources_identity_kind_smoke.sh"
        source = runner.read_text(encoding="utf-8")
        for required in (
            'go build -tags ccp_react -o "$dir/ccp-console-react" ./cmd/ccp-console',
            'artifacts+=(ccp-console-react)',
            'CCP_IDENTITY_CONSOLE="$stage/ccp-console-react" CCP_IDENTITY_REACT=1',
            'installed_react_console_gpu_references=PASS podresources=real-kubelet dra=simulated no_capacity_authority=true',
        ):
            self.assertIn(required, source)
        self.assertIn("CCP_IDENTITY_REQUIRE_REACT:", self.workflow)
        pr = self.workflow.split("  pull_request:\n", 1)[1].split("  push:\n", 1)[0]
        branches = next(line for line in pr.splitlines() if line.startswith("    branches: "))
        for base in (
            "main", "integration/portal-setup-gpu-facet-convergence-20261214",
            "integration/portal-p0-gpu-reference-20261214",
            "integration/portal-unified-delivery-20261214",
            "integration/portal-node-evidence-list-20261214",
            "fix/p02-host-inventory-full-scope-20261214",
            "test/portal-host-inventory-source-binding-20261214",
            "test/portal-scoped-reference-entry-20261214",
            "test/portal-reference-kind-positive-20261214",
        ):
            with self.subTest(base=base):
                self.assertIn(base, branches)
        job = self.workflow.split("  disposable-kind:\n", 1)[1].split("  required-kind:\n", 1)[0]
        setup = job.split("      - uses: actions/setup-node@", 1)[1].split("      - name: Install kind", 1)[0]
        self.assertNotIn("        if:", setup)
        self.assertIn("CCP_IDENTITY_REQUIRE_REACT: '1'", job)
        self.assertNotIn("github.base_ref", setup)
        self.assertIn("npm ci --no-audit --no-fund", self.workflow)
        self.assertIn("npm audit --audit-level=high", self.workflow)
        self.assertIn("npm run build", self.workflow)

    def test_installed_node_observer_is_built_invoked_and_required(self):
        runner = WORKFLOW.parents[2] / "scripts" / "podresources_identity_kind_smoke.sh"
        source = runner.read_text(encoding="utf-8")
        for required in (
            'go build -o "$dir/compute-control-panel" ./cmd/compute-control-panel',
            "artifacts+=(compute-control-panel)",
            'CCP_IDENTITY_CONTROL_PLANE="$stage/compute-control-panel"',
            "PASS: TestKindScopedPodResourcesIdentity/PinnedNodeNVIDIA ",
            "installed_node_nvidia_observation=PASS node_api=real-kind native_fixture=cpu host_attested=false capacity_authority=false",
        ):
            with self.subTest(required=required):
                self.assertIn(required, source)
        test = WORKFLOW.parents[2] / "internal" / "provider" / "podresources_identity_kind_linux_test.go"
        self.assertIn('exec.CommandContext(ctx, binary, "--observe-node-nvidia")', test.read_text(encoding="utf-8"))

    def test_installed_joint_observer_is_built_invoked_and_required(self):
        runner = WORKFLOW.parents[2] / "scripts" / "podresources_identity_kind_smoke.sh"
        source = runner.read_text(encoding="utf-8")
        for required in (
            'TMPDIR="$stage" "$stage/probe" -test.v',
            "PASS: TestKindScopedPodResourcesDRAIdentity/InstalledScopedNodeGPU ",
            "installed_scoped_node_gpu=PASS node_api=real-kind podresources=real-kubelet dra=simulated native_fixture=cpu host_attested=false capacity_authority=false",
            "installed_scoped_node_gpu_html=PASS node_api=real-kind podresources=real-kubelet dra=simulated native_fixture=cpu scope_denial=verified socket_denial=verified physical_gpu=false",
        ):
            with self.subTest(required=required):
                self.assertIn(required, source)
        test = WORKFLOW.parents[2] / "internal" / "provider" / "podresources_identity_dra_kind_linux_test.go"
        self.assertIn('exec.CommandContext(ctx, binary, "--observe-node-gpu")', test.read_text(encoding="utf-8"))
        self.assertIn('exec.CommandContext(ctx, binary, "--observe-node-gpu", "--html")', test.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
