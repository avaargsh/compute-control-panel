"""Offline CRD snapshot tests; no cluster credentials or Kubernetes writes."""
import copy
import json
from pathlib import Path
import subprocess
import sys
import unittest

import kueue_crd_preflight as preflight


# Fixed upstream v0.21 migration surface, deliberately independent of code.
KINDS = (
    "cohorts", "workloadpriorityclasses", "localqueues", "clusterqueues",
    "resourceflavors", "admissionchecks", "provisioningrequestconfigs",
    "multikueueclusters", "multikueueconfigs", "topologies", "workloads",
)
GROUP = "kueue.x-k8s.io"


def crd(plural, *, beta1=True, storage="v1beta2", stored=None, group=GROUP):
    versions = [{"name": "v1beta2", "served": True, "storage": storage == "v1beta2"}]
    if beta1:
        versions.append({"name": "v1beta1", "served": True, "storage": storage == "v1beta1"})
    return {
        "apiVersion": "apiextensions.k8s.io/v1",
        "kind": "CustomResourceDefinition",
        "metadata": {"name": f"{plural}.{group}", "uid": f"uid-{plural}",
                     "resourceVersion": "123"},
        "spec": {"group": group, "names": {"plural": plural}, "versions": versions},
        "status": {
            "storedVersions": [storage] if stored is None else stored,
            "conditions": [{"type": "Established", "status": "True"},
                           {"type": "NamesAccepted", "status": "True"}],
        },
    }


def snapshot(*, beta1=True, storage="v1beta2", stored=None):
    return {"apiVersion": "v1", "kind": "List", "metadata": {},
            "items": [crd(k, beta1=beta1, storage=storage, stored=stored) for k in KINDS]}


class PreflightTests(unittest.TestCase):
    def assert_status(self, doc, storage, current):
        result = preflight.evaluate(doc)
        self.assertEqual(result["checks"]["storage_metadata"]["status"], storage)
        self.assertEqual(result["checks"]["current_reader_crd_served"]["status"], current)
        self.assertEqual(result["checks"]["target_ccp_api"]["status"], "HOLD")
        self.assertIs(result["upgrade_approved"], False)
        return result

    def test_legacy_storage_holds_upgrade_but_current_reader_is_served(self):
        self.assert_status(snapshot(storage="v1beta1"), "HOLD", "CLEAR")

    def test_mixed_stored_versions_hold_even_when_beta2_is_storage(self):
        self.assert_status(snapshot(stored=["v1beta1", "v1beta2"]), "HOLD", "CLEAR")

    def test_clean_storage_metadata_is_not_upgrade_approval(self):
        self.assert_status(snapshot(), "CLEAR", "CLEAR")

    def test_beta2_only_breaks_current_reader_even_with_clean_storage(self):
        self.assert_status(snapshot(beta1=False), "CLEAR", "HOLD")

    def test_unserved_beta1_blocks_current_reader(self):
        doc = snapshot()
        doc["items"][-1]["spec"]["versions"][1]["served"] = False
        self.assert_status(doc, "CLEAR", "HOLD")

    def test_missing_crd_and_empty_inventory_hold(self):
        doc = snapshot()
        doc["items"].pop()
        self.assert_status(doc, "HOLD", "HOLD")
        doc["items"] = []
        self.assert_status(doc, "HOLD", "HOLD")

    def test_extra_kueue_legacy_crd_cannot_be_ignored(self):
        doc = snapshot()
        doc["items"].append(crd("other", storage="v1beta1"))
        result = self.assert_status(doc, "HOLD", "CLEAR")
        self.assertTrue(any("other." in s for s in result["checks"]["storage_metadata"]["blockers"]))

    def test_unrelated_crds_do_not_affect_kueue(self):
        doc = snapshot()
        doc["items"].append(crd("other", storage="v1beta1", group="other.example"))
        result = self.assert_status(doc, "CLEAR", "CLEAR")
        self.assertEqual(len(result["crds"]), len(KINDS))

    def test_deleting_or_unestablished_crd_holds_both_checks(self):
        for mutation in ("deleting", "unestablished"):
            with self.subTest(mutation=mutation):
                doc = snapshot()
                item = doc["items"][-1]
                if mutation == "deleting":
                    item["metadata"]["deletionTimestamp"] = "2026-12-01T00:00:00Z"
                else:
                    item["status"]["conditions"][0]["status"] = "False"
                self.assert_status(doc, "HOLD", "HOLD")

    def test_malformed_or_partial_snapshots_are_rejected(self):
        original = snapshot()
        mutations = [
            lambda d: d["metadata"].update({"continue": "next-page"}),
            lambda d: d["items"].append(copy.deepcopy(d["items"][0])),
            lambda d: d["items"][-1]["status"].pop("storedVersions"),
            lambda d: d["items"][-1]["status"].update({"storedVersions": []}),
            lambda d: d["items"][-1]["status"].update({"storedVersions": ["v1unknown"]}),
            lambda d: d["items"][-1]["status"].update({"storedVersions": ["v1beta2", "v1beta2"]}),
            lambda d: d["items"][-1]["spec"]["versions"][0].update({"storage": "true"}),
            lambda d: d["items"][-1]["spec"]["versions"][1].update({"storage": True}),
            lambda d: d["items"][-1]["spec"]["versions"][0].update({"served": False}),
            lambda d: d["items"][-1]["metadata"].update({"name": "wrong-name"}),
            lambda d: d["items"][-1]["spec"]["versions"].append(copy.deepcopy(d["items"][-1]["spec"]["versions"][0])),
            lambda d: d["items"][-1]["status"]["conditions"].append({"type": "Established", "status": "False"}),
        ]
        for i, mutate in enumerate(mutations):
            with self.subTest(case=i):
                doc = copy.deepcopy(original)
                mutate(doc)
                with self.assertRaises(ValueError):
                    preflight.evaluate(doc)

    def test_api_resource_definition_list_envelope(self):
        doc = snapshot()
        doc.update(apiVersion="apiextensions.k8s.io/v1", kind="CustomResourceDefinitionList")
        self.assert_status(doc, "CLEAR", "CLEAR")

    def test_cli_exit_codes_and_explicit_check(self):
        script = Path(preflight.__file__)
        for doc, check, exit_code in (
            (snapshot(), "storage-metadata", 0),
            (snapshot(storage="v1beta1"), "storage-metadata", 1),
            (snapshot(beta1=False), "current-reader-crd-served", 1),
            (snapshot(), "current-reader-crd-served", 0),
            (snapshot(), "target-ccp-api", 1),
            ({}, "storage-metadata", 2),
        ):
            with self.subTest(check=check, exit_code=exit_code):
                run = subprocess.run([sys.executable, str(script), "--check", check],
                                     input=json.dumps(doc), text=True, capture_output=True)
                self.assertEqual(run.returncode, exit_code, run.stderr)
                if exit_code < 2:
                    self.assertIs(json.loads(run.stdout)["upgrade_approved"], False)
                else:
                    self.assertEqual(run.stdout, "")
        run = subprocess.run([sys.executable, str(script)], input=json.dumps(snapshot()),
                             text=True, capture_output=True)
        self.assertEqual(run.returncode, 2)

    def test_cli_invalid_json_and_duplicate_keys(self):
        for raw in ("{", '{"kind":"List","kind":"List"}'):
            run = subprocess.run([sys.executable, preflight.__file__, "--check", "storage-metadata"],
                                 input=raw, text=True, capture_output=True)
            self.assertEqual(run.returncode, 2)
            self.assertEqual(run.stdout, "")


if __name__ == "__main__":
    unittest.main()
