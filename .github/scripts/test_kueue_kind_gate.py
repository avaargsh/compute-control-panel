"""Exercise the scope and actual workflow verdict without starting a cluster."""
import os
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch

import kueue_kind_gate

HEAD = "a" * 40
BASE = "b" * 40
MERGE = "c" * 40
WORKFLOW = Path(__file__).resolve().parents[1] / "workflows" / "kueue-kind-smoke.yml"


class ScopeTest(unittest.TestCase):
    def test_documentation_only_can_skip_kind(self):
        with patch.object(kueue_kind_gate, "git", side_effect=[
            HEAD.encode(), MERGE.encode(), b"README.md\0docs/quickstart.md\0"
        ]) as git:
            self.assertEqual(kueue_kind_gate.scope("pull_request", BASE, HEAD), "unrelated")
        self.assertIn("--no-renames", git.call_args.args)
        self.assertIn("-z", git.call_args.args)

    def test_relevant_paths_and_unfamiliar_paths_require_kind(self):
        for path in (b"internal/provider/kueue_adapter.go", b".github/workflows/kueue-kind-smoke.yml",
                     b"go.mod", b"cmd/compute-control-panel/node_nvidia_observation.go",
                     b"internal/provider/podresources_identity.go", b"unknown-binary\nartifact"):
            with self.subTest(path=path), patch.object(kueue_kind_gate, "git", side_effect=[
                HEAD.encode(), MERGE.encode(), b"docs/quickstart.md\0" + path + b"\0"
            ]):
                self.assertEqual(kueue_kind_gate.scope("pull_request", BASE, HEAD), "required")

    def test_unknown_or_stale_comparison_cannot_certify_scope(self):
        for result in ((BASE.encode(),), (HEAD.encode(), b""), (HEAD.encode(), b"1\n2\n"),
                       (HEAD.encode(), MERGE.encode(), b"")):
            with self.subTest(result=result), patch.object(kueue_kind_gate, "git", side_effect=result):
                with self.assertRaises(ValueError):
                    kueue_kind_gate.scope("pull_request", BASE, HEAD)
        with patch.object(kueue_kind_gate, "git", return_value=HEAD.encode()):
            with self.assertRaises(ValueError):
                kueue_kind_gate.scope("pull_request", "", HEAD)

    def test_push_and_dispatch_require_kind(self):
        for event in ("push", "workflow_dispatch"):
            with self.subTest(event=event), patch.object(kueue_kind_gate, "git", return_value=HEAD.encode()):
                self.assertEqual(kueue_kind_gate.scope(event, "", HEAD), "required")


class WorkflowTriggerTest(unittest.TestCase):
    def test_retargeting_pull_request_to_main_triggers_the_gate(self):
        source = WORKFLOW.read_text(encoding="utf-8")
        self.assertIn(
            "types: [opened, synchronize, reopened, ready_for_review, edited]",
            source,
        )
        invocation = next(line for line in source.splitlines() if "kueue_kind_gate.py scope" in line)
        self.assertTrue(invocation.rstrip().endswith('"$HEAD_SHA" >> "$GITHUB_OUTPUT"'))
        self.assertNotIn("EVENT_ACTION:", source)
        self.assertNotIn("BASE_REF_CHANGED:", source)

    def test_same_head_kind_runs_are_serialized_and_superseded(self):
        source = WORKFLOW.read_text(encoding="utf-8")
        group = next(line for line in source.splitlines() if "group: kueue-kind-" in line)
        self.assertIn("github.event.action", group)
        self.assertIn("github.event.changes.base.ref", group)
        self.assertNotIn("head.sha", group)
        self.assertIn("cancel-in-progress: true", source)

    def test_stacked_targets_include_v01_delivery_without_widening_push(self):
        source = WORKFLOW.read_text(encoding="utf-8")
        pr = source.split("  pull_request:\n", 1)[1].split("  push:\n", 1)[0]
        push = source.split("  push:\n", 1)[1].split("  workflow_dispatch:", 1)[0]
        declaration = next(line for line in pr.splitlines() if line.startswith("    branches: "))
        raw = declaration.removeprefix("    branches: ")
        self.assertTrue(raw.startswith("[") and raw.endswith("]"))
        branches = [part.strip().strip('\"\'') for part in raw[1:-1].split(",")]
        self.assertEqual(len(branches), len(set(branches)), "duplicate PR target")
        for target in (
            "main",
            "feat/native-gpu-observation-20261201",
            "integration/product-stack-20261201",
            "integration/gpu-reference-session-20261201",
            "staging/pool-kind-acceptance-20261202",
            "integration/v0.1-delivery-20261203",
            "test/portal-scoped-reference-entry-20261214",
            "test/portal-reference-kind-positive-20261214",
            "integration/portal-p0-gpu-reference-20261214",
            "integration/portal-setup-gpu-facet-convergence-20261214",
            "integration/portal-unified-delivery-20261214",
            "integration/portal-node-evidence-list-20261214",
            "fix/p02-host-inventory-full-scope-20261214",
            "test/portal-host-inventory-source-binding-20261214",
            "feat/portal-resource-search-20261214",
            "feat/react-console-vite-20261204",
            "integration/v0.2-host-runtime-consolidated-20261203",
            "integration/p02-host-inventory-portal-20261214",
            "fix/p02-host-inventory-scope-fence-20261214",
            "feat/p02-host-inventory-mtls-transport-20261214",
            "feat/p02-host-inventory-console-authorization-20261214",
            "test/portal-host-inventory-mtls-publication-20261214",
            "fix/portal-host-inventory-bound-transport-20261214",
            "feat/portal-host-inventory-session-ui-20261214",
            "feat/portal-host-inventory-user-grant-file-20261214",
            "fix/portal-host-inventory-credential-path-20261214",
        ):
            with self.subTest(target=target):
                self.assertIn(target, branches)
        self.assertIn("    branches: [main]\n", push)


    def test_host_inventory_publication_triggers_real_kind_acceptance(self):
        inventory = (WORKFLOW.parent / "inventory-kind-smoke.yml").read_text(encoding="utf-8")
        pr = inventory.split("  pull_request:\n", 1)[1].split("  workflow_dispatch:\n", 1)[0]
        for pattern in (
            "internal/consoleauth/host_inventory*.go",
            "cmd/ccp-console/host_inventory*.go",
            "cmd/ccp-console/main.go",
            "internal/consoleauth/handler.go",
            "web/src/HostInventoryReader.tsx",
            "web/src/host-inventory-reader.test.tsx",
            "web/src/host-inventory*.ts",
            "web/src/HostInventoryPanel.tsx",
            "web/src/host-inventory-panel.test.tsx",
            "web/tests/host-inventory*.node.mjs",
        ):
            with self.subTest(pattern=pattern):
                self.assertIn(f"      - '{pattern}'", pr)
        self.assertIn("ref: ${{ github.event.pull_request.head.sha || github.sha }}", inventory)
        self.assertIn("run: bash scripts/kubeinventory_kind_smoke.sh", inventory)

class WorkflowVerdictTest(unittest.TestCase):
    def test_verdict_truth_table(self):
        source = WORKFLOW.read_text(encoding="utf-8")
        step = source.split("      - name: Require successful relevant kind execution\n", 1)[1]
        recipe = step.split("        run: |\n", 1)[1]
        command = "\n".join(line[10:] for line in recipe.splitlines())
        for scope_result, kind_scope, kind_result, expected in (
            ("success", "required", "success", 0),
            ("success", "unrelated", "skipped", 0),
            ("success", "required", "skipped", 1),
            ("success", "required", "cancelled", 1),
            ("success", "required", "failure", 1),
            ("success", "unrelated", "cancelled", 1),
            ("failure", "", "skipped", 1),
            ("cancelled", "", "skipped", 1),
            ("success", "", "success", 1),
        ):
            with self.subTest(scope=scope_result, path=kind_scope, outcome=kind_result):
                result = subprocess.run(
                    ["bash", "-c", command],
                    env=dict(os.environ, SCOPE_RESULT=scope_result, KIND_SCOPE=kind_scope,
                             KIND_RESULT=kind_result),
                    capture_output=True,
                    check=False,
                )
                self.assertEqual(result.returncode, expected, result.stderr)


class TargetAcceptanceWiringTest(unittest.TestCase):
    def test_fresh_target_remains_in_required_disposable_job(self):
        workflow = WORKFLOW.read_text(encoding="utf-8")
        job = workflow.split("  disposable-kind:\n", 1)[1].split("  required-kind:\n", 1)[0]
        self.assertIn("go install sigs.k8s.io/kind@v0.30.0", job)
        self.assertIn("go install sigs.k8s.io/kind@v0.33.0", job)
        self.assertLess(job.index("run: bash scripts/kueue_kind_smoke.sh"),
                        job.index("run: bash scripts/kueue_v021_kind_smoke.sh"))
        self.assertIn("bash -n scripts/kueue_v021_kind_smoke.sh", job)
        self.assertIn("'scripts/kueue_v021_kind_smoke.sh'", workflow)
        self.assertIn("bash -n scripts/kueue_v021_dra_release_kind_smoke.sh", job)
        self.assertIn("'scripts/kueue_v021_dra_release_kind_smoke.sh'", workflow)
        self.assertIn("bash -n scripts/kueue_v021_capacity_kind_smoke.sh", job)
        self.assertIn("'scripts/kueue_v021_capacity_kind_smoke.sh'", workflow)

    def test_target_queue_candidate_runs_before_and_after_fixture_deletion(self):
        script = (WORKFLOW.parents[2] / "scripts" / "kueue_v021_kind_smoke.sh").read_text(
            encoding="utf-8"
        )
        self.assertLess(script.index("queue_candidate binding"),
                        script.index("rollout restart deployment/kueue-controller-manager"))
        self.assertLess(script.index("rollout restart deployment/kueue-controller-manager"),
                        script.index("queue_candidate recovered"))
        self.assertLess(script.index("queue_candidate recovered"),
                        script.index('delete job "$job"'))
        self.assertIn('queue_reserved_once', script)
        self.assertIn('.status.reservingWorkloads == 1 and .status.admittedWorkloads == 1', script)
        self.assertLess(script.index("wait_for \"controller Workload/Pod absence and idle queue\" released"),
                        script.index("queue_candidate clear"))
        self.assertLess(script.index("queue_candidate clear"),
                        script.index('observe stale "$uid" v1beta2 Failed'))
        self.assertLess(script.index('observe stale "$uid" v1beta2 Failed'),
                        script.index("queue_candidate stale"))
        self.assertIn("resourceNames: [ccp-v21]", script)
        self.assertIn("resourceNames: [$workload_name]", script)
        self.assertIn("create token queue-candidate --duration=20m", script)
        self.assertIn("-test.run '^TestKueueV1Beta2QueueCandidateKind$'", script)

    def test_dra_composite_acceptance_is_required_and_uses_fresh_processes(self):
        root = WORKFLOW.parents[2]
        parent = (root / "scripts/kueue_v021_kind_smoke.sh").read_text(encoding="utf-8")
        script = (root / "scripts/kueue_v021_dra_release_kind_smoke.sh").read_text(encoding="utf-8")
        self.assertLess(parent.index("queue_candidate stale"),
                        parent.index('bash scripts/kueue_v021_dra_release_kind_smoke.sh "$name" "$dir"'))
        self.assertIn('bash scripts/dra_example_kind_smoke.sh setup-kueue-v21 "$name" "$dir"', script)
        self.assertLess(script.index("dra_candidate capture"), script.index('delete job "$job"'))
        self.assertLess(script.index('wait_for "simulated DRA Pod/Claim/Workload teardown and idle queue"'),
                        script.index("dra_candidate released"))
        self.assertIn("-test.run '^TestKueueV1Beta2DRAReleaseKind$'", script)
        self.assertIn("create token dra-release-reader --duration=20m", script)
        self.assertIn("resourceNames: [$claim_name]", script)
        self.assertIn("resourceNames: [$pod_name]", script)
        self.assertIn("resourceNames: [$workload_name]", script)

    def test_dra_fixture_refuses_without_opt_in_or_private_context(self):
        script = WORKFLOW.parents[2] / "scripts" / "kueue_v021_dra_release_kind_smoke.sh"
        env = dict(os.environ)
        env.pop("CCP_DISPOSABLE_KIND_SMOKE", None)
        result = subprocess.run(["bash", str(script)], env=env, capture_output=True,
                                text=True, check=False)
        self.assertEqual(result.returncode, 2)
        self.assertIn("explicit disposable v0.21 fixture required", result.stderr)
        env["CCP_DISPOSABLE_KIND_SMOKE"] = "1"
        result = subprocess.run(["bash", str(script), "production", "/tmp/not-a-ccp-fixture"],
                                env=env, capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 2)
        self.assertIn("refusing non-disposable v0.21 context", result.stderr)

    def test_capacity_quota_fixture_is_required_and_never_uses_placement(self):
        root = WORKFLOW.parents[2]
        parent = (root / "scripts/kueue_v021_kind_smoke.sh").read_text(encoding="utf-8")
        config = (root / "scripts/kueue_v021_dra_release_kind_smoke.sh").read_text(encoding="utf-8")
        script = root / "scripts/kueue_v021_capacity_kind_smoke.sh"
        source = script.read_text(encoding="utf-8")
        self.assertLess(parent.index("bash scripts/kueue_v021_dra_release_kind_smoke.sh"),
                        parent.index("bash scripts/kueue_v021_capacity_kind_smoke.sh"))
        self.assertIn("name: ccp-capacity.example.com/memory", config)
        self.assertIn("allowMultipleAllocations: true", source)
        self.assertIn("nodeSelector: {$selector: 'true'}", source)
        self.assertIn(".status.allocation == null", source)
        self.assertIn("queue_at 40 2", source)
        self.assertIn("queue_at 48 2", source)
        self.assertLess(source.index("capacity_candidate before"),
                        source.index("capacity_candidate recovered"))
        self.assertLess(source.index("capacity_candidate recovered"),
                        source.index("delete job cap-a"))
        self.assertLess(source.index("delete job cap-a"), source.index("capacity_candidate readmitted"))
        self.assertIn("-test.run '^TestKueueV1Beta2CapacityQuotaKind$'", source)
        env = dict(os.environ)
        env.pop("CCP_DISPOSABLE_KIND_SMOKE", None)
        result = subprocess.run(["bash", str(script)], env=env, capture_output=True,
                                text=True, check=False)
        self.assertEqual(result.returncode, 2)
        self.assertIn("explicit disposable capacity fixture required", result.stderr)
        env["CCP_DISPOSABLE_KIND_SMOKE"] = "1"
        result = subprocess.run(["bash", str(script), "production", "/tmp/not-a-ccp-fixture"],
                                env=env, capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 2)
        self.assertIn("refusing non-disposable v0.21 context", result.stderr)

    def test_target_script_refuses_without_explicit_opt_in(self):
        script = WORKFLOW.parents[2] / "scripts" / "kueue_v021_kind_smoke.sh"
        env = dict(os.environ)
        env.pop("CCP_DISPOSABLE_KIND_SMOKE", None)
        result = subprocess.run(["bash", str(script)], env=env, capture_output=True,
                                text=True, check=False)
        self.assertEqual(result.returncode, 2)
        self.assertIn("explicit disposable opt-in required", result.stderr)


if __name__ == "__main__":
    unittest.main()
