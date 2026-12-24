#!/usr/bin/env python3
"""Fail-closed OCR of the physical-device status field in the CCP 390px fixture."""
import argparse
import hashlib
from io import BytesIO
import json
from pathlib import Path
import subprocess
import sys
import unicodedata

from PIL import Image

MODEL_SHA256 = "a5fcb6f0db1e1d6d8522f39db4e848f05984669172e584e8d76b6b3141e1f730"
FIELD_BOX = (117, 504, 330, 551)
EXPECTED = ["物理设备状态", "未验证"]


def verdict(raw):
    return [
        "".join(unicodedata.normalize("NFKC", line).split())
        for line in raw.splitlines() if line.strip()
    ]


def recognize(data, tessdata):
    with Image.open(BytesIO(data), formats=["PNG"]) as image:
        if image.size != (390, 960) or image.n_frames != 1:
            raise ValueError("expected one PNG frame at 390x960")
        x1, y1, x2, y2 = FIELD_BOX
        enlarged = image.crop(FIELD_BOX).resize(((x2-x1)*4, (y2-y1)*4), Image.Resampling.BICUBIC)
        buffer = BytesIO()
        enlarged.save(buffer, format="PNG")
    run = subprocess.run(
        ["tesseract", "stdin", "stdout", "--tessdata-dir", str(tessdata.resolve()),
         "-l", "chi_sim", "--oem", "1", "--psm", "6"],
        input=buffer.getvalue(), capture_output=True, timeout=10, check=True,
    )
    return verdict(run.stdout.decode("utf-8"))


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("image", type=Path)
    ap.add_argument("--tessdata", type=Path, required=True)
    opt = ap.parse_args()
    receipt = {"image": opt.image.name, "field_box": FIELD_BOX, "status": "FAIL"}
    try:
        model = opt.tessdata / "chi_sim.traineddata"
        if model.stat().st_size > 3_000_000 or hashlib.sha256(model.read_bytes()).hexdigest() != MODEL_SHA256:
            raise ValueError("unexpected OCR model")
        if opt.image.stat().st_size > 2_000_000:
            raise ValueError("image exceeds 2 MB")
        data = opt.image.read_bytes()
        receipt["image_sha256"] = hashlib.sha256(data).hexdigest()
        receipt["model_sha256"] = MODEL_SHA256
        receipt["recognized_lines"] = recognize(data, opt.tessdata)
        if receipt["recognized_lines"] != EXPECTED:
            raise ValueError("expected exactly the physical-device label followed by unverified")
        receipt["status"] = "PASS"
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        receipt["reason"] = str(error)
    print(json.dumps(receipt, ensure_ascii=False, sort_keys=True))
    return int(receipt["status"] != "PASS")


if __name__ == "__main__":
    sys.exit(main())
