#!/usr/bin/env python3
"""Safety-gate regressions for the source first-run wrapper."""
import importlib.util
import json
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location("first_run", Path(__file__).with_name("react-first-run.py"))
first_run = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(first_run)


def doctor_result(checks, overall="pass", rc=0):
    return subprocess.CompletedProcess([], rc, json.dumps({
        "schema_version": "1.0", "project": "ccp", "target": "source-demo-default-port",
        "business_verification": "not_run", "overall": overall, "checks": checks,
    }), "")


def check(id_, status, code, **fields):
    return {"id": id_, "status": status, "code": code, "required": True, **fields}


class FirstRunTest(unittest.TestCase):
    def test_invalid_sha_fails_before_calling_git(self):
        with patch.object(first_run, "checked_output") as output:
            with self.assertRaisesRegex(first_run.FirstRunError, "SOURCE_SHA_INVALID"):
                first_run.check_checkout("main")
            output.assert_not_called()

    def test_wrong_sha_never_inspects_build_output(self):
        with patch.object(first_run.shutil, "which", return_value="/usr/bin/git"), \
             patch.object(first_run, "checked_output", side_effect=[str(first_run.ROOT), "a"*40]), \
             patch.object(first_run.os.path, "lexists") as exists:
            with self.assertRaisesRegex(first_run.FirstRunError, "SOURCE_SHA_MISMATCH"):
                first_run.check_checkout("b"*40)
            exists.assert_not_called()

    def test_dirty_checkout_rejected(self):
        with patch.object(first_run.shutil, "which", return_value="/usr/bin/git"), \
             patch.object(first_run, "checked_output", side_effect=[str(first_run.ROOT), "a"*40, " M README.md"]):
            with self.assertRaisesRegex(first_run.FirstRunError, "CHECKOUT_NOT_CLEAN"):
                first_run.check_checkout("a"*40)

    def test_existing_outputs_rejected(self):
        with patch.object(first_run.shutil, "which", return_value="/usr/bin/git"), \
             patch.object(first_run, "checked_output", side_effect=[str(first_run.ROOT), "a"*40, ""]), \
             patch.object(first_run.os.path, "lexists", return_value=True):
            with self.assertRaisesRegex(first_run.FirstRunError, "BUILD_OUTPUT_EXISTS"):
                first_run.check_checkout("a"*40)

    def test_known_port_occupancy_allows_only_new_ephemeral_instance(self):
        busy = check("listen_port", "fail", "PORT_IN_USE", remediation={
            "id": "select-free-loopback-port", "auto_apply": True, "scope": "current_demo_instance",
        })
        response = doctor_result([busy], overall="blocked", rc=1)
        with patch.object(first_run, "capture", return_value=response), \
             patch.object(first_run.shutil, "which", return_value="/usr/bin/tool"), \
             patch.object(first_run, "checked_output", return_value="v22.23.5"):
            self.assertEqual(first_run.check_environment()["overall"], "blocked")
        for checks in ([{**busy, "remediation": {"id":"stop-unrelated-process"}}],
                       [busy, check("go","fail","GO_NOT_FOUND")],
                       [check("listen_port","unknown","PORT_UNKNOWN")]):
            with self.subTest(checks=checks), patch.object(first_run, "capture", return_value=doctor_result(checks, overall="blocked",rc=1)):
                with self.assertRaisesRegex(first_run.FirstRunError, "DOCTOR_BLOCKED"):
                    first_run.check_environment()

    def test_node_major_and_missing_make_are_blockers(self):
        response = doctor_result([check("listen_port","pass","PORT_FREE")])
        with patch.object(first_run, "capture", return_value=response), \
             patch.object(first_run.shutil, "which",return_value="/usr/bin/tool"), \
             patch.object(first_run,"checked_output",return_value="v24.24.0"):
            with self.assertRaisesRegex(first_run.FirstRunError,"NODE_22_REQUIRED"):
                first_run.check_environment()
        with patch.object(first_run,"capture",return_value=response), \
             patch.object(first_run.shutil,"which",side_effect=lambda name: None if name=="make" else "/usr/bin/tool"):
            with self.assertRaisesRegex(first_run.FirstRunError,"MAKE_NOT_FOUND"):
                first_run.check_environment()

if __name__ == "__main__":
    unittest.main()
