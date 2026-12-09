import copy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).parent))
from review_migration_snapshot import review


class ReviewTests(unittest.TestCase):
    def setUp(self):
        self.repo = "avaargsh/compute-control-panel"
        self.number = "275"
        self.head = "a" * 40
        self.main = "b" * 40
        self.source = self.repo
        self.pr = {"number": 275, "state": "open", "base": {"repo": {"full_name": self.repo}, "ref": "main", "sha": self.main},
                   "head": {"sha": self.head, "repo": {"full_name": self.source}}}
        self.main_seen = self.main
        self.target_heads = {"integration/staging": "c" * 40}
        self.baseline = [{"path": "migrations/0001_init.sql", "type": "blob", "mode": "100644", "sha": "1" * 40}]
        self.candidate = copy.deepcopy(self.baseline)

    def get(self, route):
        if route == f"repos/{self.repo}/pulls/275":
            return copy.deepcopy(self.pr)
        if route == f"repos/{self.repo}/branches/main":
            return {"commit": {"sha": self.main_seen}}
        prefix = f"repos/{self.repo}/git/ref/heads/"
        if route.startswith(prefix):
            target = route.removeprefix(prefix)
            return {"ref": "refs/heads/" + target,
                    "object": {"type": "commit", "sha": self.target_heads[target]}}
        self.fail(f"unexpected route: {route}")

    def files(self, repo, sha):
        if (repo, sha) == (self.repo, self.main):
            return copy.deepcopy(self.baseline)
        if (repo, sha) == (self.source, self.head):
            return copy.deepcopy(self.candidate)
        self.fail("unexpected tree metadata request")

    def run_review(self):
        return review(self.repo, self.number, self.head, self.main, get=self.get, tree=self.files)

    def test_exact_snapshot_passes(self):
        result = self.run_review()
        self.assertEqual(result["status"], "PASS")
        self.assertEqual(result["assessment"], "manual_advisory_only")
        self.assertEqual(result["target_ref"], "main")
        self.assertEqual(result["target_sha"], self.main)
        self.assertEqual(result["source_repository"], self.repo)

    def test_stacked_pr_receipt_contains_actual_target(self):
        self.pr["base"].update(ref="integration/staging", sha="c" * 40)
        receipt = self.run_review()
        self.assertEqual(receipt["status"], "PASS")
        self.assertEqual(receipt["target_ref"], "integration/staging")
        self.assertEqual(receipt["target_sha"], "c" * 40)
        self.assertEqual(receipt["main_sha"], self.main)

    def test_main_target_must_match_trusted_main(self):
        self.pr["base"]["sha"] = "c" * 40
        self.files = lambda *a: self.fail("must reject stale PR base before reading trees")
        with self.assertRaisesRegex(ValueError, "PR main base"):
            self.run_review()

    def test_invalid_target_rejected_before_fetching_trees(self):
        valid = copy.deepcopy(self.pr["base"])
        for field, value in (("ref", None), ("ref", ""), ("ref", " main"),
                             ("sha", None), ("sha", "invalid")):
            with self.subTest(field=field, value=value):
                self.pr["base"] = copy.deepcopy(valid)
                self.pr["base"][field] = value
                self.files = lambda *a: self.fail("must reject invalid target before reading trees")
                with self.assertRaisesRegex(ValueError, "invalid PR target"):
                    self.run_review()

    def test_retarget_rejected_after_fetching_trees(self):
        files = self.files
        def retarget(repo, sha):
            value = files(repo, sha)
            if sha == self.head:
                self.pr["base"]["ref"] = "integration/staging"
                self.target_heads["integration/staging"] = self.main
            return value
        self.files = retarget
        with self.assertRaisesRegex(ValueError, "PR target changed"):
            self.run_review()

    def test_stacked_target_advance_rejected_after_fetching_trees(self):
        self.pr["base"].update(ref="integration/staging", sha="c" * 40)
        files = self.files
        def advance(repo, sha):
            value = files(repo, sha)
            if sha == self.head:
                self.pr["base"]["sha"] = "d" * 40
                self.target_heads["integration/staging"] = "d" * 40
            return value
        self.files = advance
        with self.assertRaisesRegex(ValueError, "PR target changed"):
            self.run_review()

    def test_stale_stacked_target_ref_rejected_before_tree_reads(self):
        self.pr["base"].update(ref="integration/staging", sha="c" * 40)
        self.target_heads["integration/staging"] = "d" * 40
        self.files = lambda *a: self.fail("must reject stale target before reading trees")
        with self.assertRaisesRegex(ValueError, "live PR target"):
            self.run_review()

    def test_live_stacked_target_can_move_without_pr_metadata_change(self):
        self.pr["base"].update(ref="integration/staging", sha="c" * 40)
        files = self.files
        def advance(repo, sha):
            value = files(repo, sha)
            if sha == self.head:
                self.target_heads["integration/staging"] = "d" * 40
            return value
        self.files = advance
        with self.assertRaisesRegex(ValueError, "live PR target"):
            self.run_review()

    def test_target_ref_path_cannot_traverse(self):
        self.pr["base"].update(ref="integration/../main", sha=self.main)
        self.files = lambda *a: self.fail("must reject invalid target before reading trees")
        with self.assertRaisesRegex(ValueError, "invalid PR target"):
            self.run_review()

    def test_legal_append_passes(self):
        self.candidate.append({"path": "migrations/0002_extra.sql", "type": "blob", "mode": "100644", "sha": "2" * 40})
        self.assertEqual(self.run_review()["migration_versions_head"], 2)

    def test_applied_content_rewrite_rejected(self):
        self.candidate[0]["sha"] = "2" * 40
        self.assertIn("rewrites immutable", self.run_review()["problems"][0])

    def test_applied_deletion_rejected(self):
        self.candidate.clear()
        self.assertIn("is missing", self.run_review()["problems"][0])

    def test_duplicate_rejected(self):
        self.candidate.append({"path": "migrations/0001_duplicate.sql", "type": "blob", "mode": "100644", "sha": "2" * 40})
        self.assertEqual(self.run_review()["status"], "FAIL")

    def test_mode_only_symlink_change_cannot_pass(self):
        self.candidate[0]["mode"] = "120000"
        self.assertEqual(self.run_review()["status"], "FAIL")

    def test_new_numbered_symlink_rejected(self):
        self.candidate.append({"path": "migrations/0002_link.sql", "type": "blob",
                               "mode": "120000", "sha": "2" * 40})
        self.assertEqual(self.run_review()["status"], "FAIL")

    def test_missing_mode_or_invalid_sha_rejected(self):
        for field, value in (("mode", None), ("sha", "not-a-git-object")):
            with self.subTest(field=field):
                self.candidate = copy.deepcopy(self.baseline)
                self.candidate[0][field] = value
                self.assertEqual(self.run_review()["status"], "FAIL")

    def test_new_migration_with_invalid_git_object_rejected(self):
        self.candidate.append({"path": "migrations/0002_new.sql", "type": "blob",
                               "mode": "100644", "sha": "not-a-git-object"})
        self.assertEqual(self.run_review()["status"], "FAIL")

    def test_migration_gap_and_malformed_name_rejected(self):
        for path in ("migrations/0003_gap.sql", "migrations/extra.sql"):
            with self.subTest(path=path):
                self.candidate = copy.deepcopy(self.baseline)
                self.candidate.append({"path": path, "type": "blob", "mode": "100644",
                                       "sha": "2" * 40})
                self.assertEqual(self.run_review()["status"], "FAIL")

    def test_candidate_and_fixture_sql_outside_top_level_ignored(self):
        self.candidate.extend([
            {"path": "migrations/candidates/extra.sql", "type": "blob",
             "mode": "100644", "sha": "2" * 40},
            {"path": "migrations/tests/0003_gap.sql", "type": "blob",
             "mode": "100644", "sha": "3" * 40},
        ])
        self.assertEqual(self.run_review()["status"], "PASS")

    def test_branch_move_rejected_before_fetching_trees(self):
        self.main_seen = "0" * 40
        self.files = lambda *a: self.fail("must fail before reading trees")
        with self.assertRaisesRegex(ValueError, "main moved"):
            self.run_review()

    def test_candidate_move_rejected_after_fetching_trees(self):
        files = self.files
        def move(repo, sha):
            value = files(repo, sha)
            if sha == self.head:
                self.pr["head"]["sha"] = "0" * 40
            return value
        self.files = move
        with self.assertRaisesRegex(ValueError, "head does not match"):
            self.run_review()

    def test_closed_pr_rejected(self):
        self.pr["state"] = "closed"
        with self.assertRaisesRegex(ValueError, "open PR"):
            self.run_review()

    def test_non_numeric_input_rejected(self):
        self.number = "275?evil"
        with self.assertRaisesRegex(ValueError, "invalid repository or PR"):
            self.run_review()

    def test_missing_fork_rejected(self):
        self.pr["head"]["repo"] = None
        with self.assertRaisesRegex(ValueError, "unavailable"):
            self.run_review()

    def test_fork_tree_is_read_as_metadata_only(self):
        self.source = "fork-owner/example"
        self.pr["head"]["repo"]["full_name"] = self.source
        self.assertEqual(self.run_review()["status"], "PASS")


if __name__ == "__main__":
    unittest.main()
