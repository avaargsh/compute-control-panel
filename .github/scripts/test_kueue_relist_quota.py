"""Exercise the exact disposable Kueue snapshot jq program without a cluster."""
import copy
import json
from pathlib import Path
import subprocess
import unittest


ROOT = Path(__file__).resolve().parents[2]
FILTER = ROOT / "scripts/kueue_relist_quota_snapshot.jq"


def workload(uid, cpu="100m", flavor="default", count=1):
    return {
        "metadata": {"uid": uid, "namespace": "smoke", "ownerReferences": [
            {"kind": "Job", "uid": "job" if uid == "target" else "other-job"}]},
        "status": {"conditions": [{"type": k, "status": "True"}
                                   for k in ("QuotaReserved", "Admitted")],
                   "admission": {"clusterQueue": "ccp-smoke", "podSetAssignments": [
                       {"name": "main", "resourceUsage": {"cpu": cpu},
                        "flavors": {"cpu": flavor}, "count": count}]}},
    }


def snapshot(phase, items, *, q2_changes=None, list_changes=None, metadata_changes=None):
    count = 2 if phase == "before" else 1
    queue = {"metadata": {"uid": "queue", "name": "ccp-smoke", "resourceVersion": str(count)},
             "status": {"admittedWorkloads": count, "reservingWorkloads": count}}
    q2 = copy.deepcopy(queue)
    if q2_changes:
        q2["metadata"].update(q2_changes)
    workload_list = {"apiVersion": "kueue.x-k8s.io/v1beta1", "kind": "WorkloadList",
                     "metadata": {"resourceVersion": "list"}, "items": items}
    if list_changes:
        workload_list.update(list_changes)
    if metadata_changes:
        workload_list["metadata"].update(metadata_changes)
    args = ["jq", "-nce", "--argjson", "q", json.dumps(queue),
            "--argjson", "q2", json.dumps(q2), "--argjson", "w",
            json.dumps(workload_list),
            "--arg", "uid", "target", "--arg", "job", "job", "--arg", "ns", "smoke",
            "--arg", "phase", phase, "-f", str(FILTER)]
    result = subprocess.run(args, capture_output=True, text=True, check=False)
    return result.returncode, json.loads(result.stdout) if result.returncode == 0 else None


class QuotaSnapshotTest(unittest.TestCase):
    def test_other_reservations_compare_actual_assignments(self):
        before_rc, before = snapshot("before", [workload("target"), workload("other")])
        self.assertEqual(before_rc, 0)
        self.assertEqual(before["target_assignments"][0]["resourceUsage"], {"cpu": "100m"})
        for name, other, same in (
            ("unchanged", workload("other"), True),
            ("quantity", workload("other", cpu="200m"), False),
            ("flavor", workload("other", flavor="alternate"), False),
            ("pod count", workload("other", count=2), False),
            ("replacement", workload("successor"), False),
        ):
            with self.subTest(name=name):
                rc, after = snapshot("after", [other])
                self.assertEqual(rc, 0)
                self.assertEqual(after["target_assignments"], [])
                self.assertEqual(before["other_reservations"] == after["other_reservations"], same)
        rc, after = snapshot("after", [])
        self.assertEqual(rc, 0)
        self.assertNotEqual(before["other_reservations"], after["other_reservations"])

    def test_fail_closed_snapshot(self):
        incomplete = workload("other")
        incomplete["status"]["admission"]["podSetAssignments"] = []
        for name, phase, items, changes in (
            ("queue changed", "before", [workload("target")], {"uid": "replacement"}),
            ("queue RV changed", "before", [workload("target")], {"resourceVersion": "different"}),
            ("target still present", "after", [workload("target")], None),
            ("target missing", "before", [], None),
            ("other assignments missing", "before", [workload("target"), incomplete], None),
            ("unknown phase", "unknown", [], None),
        ):
            with self.subTest(name=name):
                rc, report = snapshot(phase, items, q2_changes=changes)
                self.assertNotEqual(rc, 0)
                self.assertIsNone(report)

    def test_native_complete_workload_list_required(self):
        for name, fields, metadata in (
            ("generic kubectl List", {"apiVersion": "v1", "kind": "List"}, None),
            ("wrong API version", {"apiVersion": "kueue.x-k8s.io/v1beta2"}, None),
            ("continued page", None, {"continue": "next-page"}),
            ("missing list RV", None, {"resourceVersion": ""}),
        ):
            with self.subTest(name=name):
                rc, report = snapshot("before", [workload("target")],
                                      list_changes=fields, metadata_changes=metadata)
                self.assertNotEqual(rc, 0)
                self.assertIsNone(report)


if __name__ == "__main__":
    unittest.main(verbosity=2)
