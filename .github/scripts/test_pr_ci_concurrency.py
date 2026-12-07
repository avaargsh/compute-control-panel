"""Pin PR-scoped workflow cancellation without cancelling post-merge checks."""

import re
import unittest
from pathlib import Path


WORKFLOWS = Path(__file__).resolve().parents[1] / "workflows"


class PRCIConcurrencyTests(unittest.TestCase):
    def assert_concurrency(self, name, group, cancel):
        workflow = (WORKFLOWS / name).read_text(encoding="utf-8")
        blocks = re.findall(r"^concurrency:\n((?:  [^\n]*\n)+)", workflow, re.M)
        self.assertEqual(len(blocks), 1, f"{name}: one workflow-level group required")
        self.assertEqual(
            blocks[0].splitlines(),
            [f"  group: {group}", f"  cancel-in-progress: {cancel}"],
        )
        self.assertIn("\npermissions:\n  contents: read\n", workflow)

    def assert_go_events(self, workflow):
        # Pin the top-level triggers, not a substring that can also match a
        # job or comment. An explanatory comment must not change the policy.
        blocks = re.findall(r"^on:\n((?:[ \t]+[^\n]*\n|#[^\n]*\n|\n)*)", workflow, re.M)
        self.assertEqual(len(blocks), 1, "go.yml: one workflow-level on block required")
        self.assertEqual(
            [line for line in blocks[0].splitlines()
             if line.strip() and not line.lstrip().startswith("#")],
            [
                "  push:",
                '    branches: [main, "feat/go-foundation", "staging/facility-trusted-writer-20261207"]',
                "  pull_request:",
            ],
        )

    def test_go_pr_scope_preserves_independent_push_runs(self):
        self.assert_concurrency(
            "go.yml",
            "ccp-go-${{ github.event_name }}-${{ github.event.pull_request.number || github.run_id }}",
            "${{ github.event_name == 'pull_request' }}",
        )
        self.assert_go_events((WORKFLOWS / "go.yml").read_text(encoding="utf-8"))

    def test_go_event_policy_ignores_explanatory_comments(self):
        workflow = (WORKFLOWS / "go.yml").read_text(encoding="utf-8")
        self.assert_go_events(workflow.replace(
            "  push:\n", "  push:\n    # keep independent candidate runs\n\n", 1
        ))

    def test_go_event_policy_rejects_missing_or_extra_triggers(self):
        workflow = (WORKFLOWS / "go.yml").read_text(encoding="utf-8")
        for old, new in (
            ('main, ', ''),
            (', "feat/go-foundation"', ''),
            (', "staging/facility-trusted-writer-20261207"', ''),
            ('"staging/facility-trusted-writer-20261207"', '"staging/**"'),
            ('"staging/facility-trusted-writer-20261207"', '"staging/facility-trusted-writer-20261207", "extra"'),
            ("    branches:", "    branches-ignore:"),
            ("  pull_request:\n", "  # pull_request:\n"),
            ("  pull_request:\n", "  pull_request:\n  workflow_dispatch:\n"),
        ):
            with self.subTest(old=old, new=new):
                self.assertIn(old, workflow)
                with self.assertRaises(AssertionError):
                    self.assert_go_events(workflow.replace(old, new, 1))

    def test_evidence_keeps_ready_and_edit_events(self):
        self.assert_concurrency(
            "main-pr-evidence.yml",
            "ccp-evidence-pr-${{ github.event.pull_request.number }}",
            "true",
        )
        workflow = (WORKFLOWS / "main-pr-evidence.yml").read_text(encoding="utf-8")
        self.assertIn("types: [opened, synchronize, reopened, edited, ready_for_review]", workflow)

    def test_migration_retains_trusted_pr_target_trigger(self):
        self.assert_concurrency(
            "migration-lineage.yml",
            "ccp-migration-pr-${{ github.event.pull_request.number }}",
            "true",
        )
        workflow = (WORKFLOWS / "migration-lineage.yml").read_text(encoding="utf-8")
        self.assertIn("  pull_request_target:\n", workflow)
        self.assertIn("types: [opened, reopened, synchronize, edited]", workflow)


if __name__ == "__main__":
    unittest.main()
