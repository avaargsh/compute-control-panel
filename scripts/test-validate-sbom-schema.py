#!/usr/bin/env python3
"""Exercise the real pinned upstream JSON Schema plus CCP graph constraints."""
import importlib.util
from pathlib import Path
import sys
import tempfile
import unittest

from jsonschema import ValidationError

spec = importlib.util.spec_from_file_location("schema", Path(__file__).with_name("validate-sbom-schema.py"))
schema = importlib.util.module_from_spec(spec)
spec.loader.exec_module(schema)
SCHEMA_DIR = Path(sys.argv.pop(1))


class SchemaTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.checker = schema.validator(SCHEMA_DIR)

    def document(self):
        return {
            "bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
            "metadata": {"component": {"type": "application", "name": "fixture", "bom-ref": "root"}},
            "components": [{"type": "application", "name": "fixture-binary", "bom-ref": "bin"}],
            "dependencies": [{"ref": "root", "dependsOn": ["bin"]}],
            "compositions": [{"aggregate": "incomplete", "assemblies": ["root"], "dependencies": ["bin"]}],
        }

    def test_valid(self):
        self.assertEqual(schema.validate(self.document(), self.checker), 1)

    def test_real_schema_rejects_invalid_component(self):
        doc = self.document()
        del doc["components"][0]["type"]
        with self.assertRaises(ValidationError):
            schema.validate(doc, self.checker)

    def test_graph_rejects_duplicate_and_dangling_refs(self):
        doc = self.document()
        doc["components"].append(dict(doc["components"][0], name="other-binary"))
        with self.assertRaisesRegex(ValueError, "duplicate bom-ref"):
            schema.validate(doc, self.checker)
        doc = self.document()
        doc["dependencies"][0]["dependsOn"] = ["unknown"]
        with self.assertRaisesRegex(ValueError, "unknown dependency"):
            schema.validate(doc, self.checker)

    def test_incomplete_scope(self):
        doc = self.document()
        doc["compositions"][0]["aggregate"] = "complete"
        with self.assertRaisesRegex(ValueError, "must be incomplete"):
            schema.validate(doc, self.checker)

    def test_decode_rejects_duplicate_keys(self):
        with self.assertRaisesRegex(ValueError, "duplicate JSON key"):
            schema.decode(b'{"version":1,"version":2}')

    def test_schema_tampering_denied(self):
        with tempfile.TemporaryDirectory() as folder:
            target = Path(folder)
            for name in schema.SCHEMA_DIGESTS:
                (target / name).write_bytes((SCHEMA_DIR / name).read_bytes())
            with (target / "spdx.schema.json").open("ab") as stream:
                stream.write(b" ")
            with self.assertRaisesRegex(ValueError, "schema digest mismatch"):
                schema.validator(target)


if __name__ == "__main__":
    unittest.main()
