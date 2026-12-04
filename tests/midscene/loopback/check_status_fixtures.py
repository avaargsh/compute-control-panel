"""Execute the pinned mobile screenshot OCR control matrix."""
import argparse
import json
from pathlib import Path
import subprocess
import sys

from verify_mobile_status import EXPECTED

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--tessdata", type=Path, required=True)
args = parser.parse_args()
root = Path(__file__).parent
cases = [(root / "fixtures/screenshots/CCP-GPU-mobile-390.png", 0)]
cases.extend((root / "controls" / f"{name}.png", 1) for name in (
    "false-verified", "missing-status", "two-statuses", "unverified-on-wrong-field",
))
for path, expected_code in cases:
    result = subprocess.run(
        [sys.executable, str(root / "verify_mobile_status.py"), str(path),
         "--tessdata", str(args.tessdata)],
        check=False, text=True, capture_output=True, timeout=20,
    )
    data = json.loads(result.stdout)
    if result.returncode != expected_code or (
        expected_code and data.get("reason") !=
        "expected exactly the physical-device label followed by unverified"
    ) or (not expected_code and data.get("recognized_lines") != EXPECTED):
        raise SystemExit(f"Unexpected result for {path.name}: {data}; stderr={result.stderr}")
    print(json.dumps({**data, "expected_status": "FAIL" if expected_code else "PASS"},
                     ensure_ascii=False, sort_keys=True))
