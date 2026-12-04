#!/usr/bin/env python3
"""Collect exact linked-module and Go toolchain legal texts for a release bundle.

This is a conservative filename-based evidence collection, not legal clearance.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess

BINARIES = ("ccp-demo", "ccp-console", "compute-control-panel", "migrate", "kueue-observe")
LEGAL = re.compile(r"^(?:LICEN[CS]E|COPYING|COPYRIGHT|NOTICE|PATENTS|AUTHORS|UNLICENSE|THIRD[-_ ]PARTY(?:[-_ ]LICEN[CS]ES)?)(?:\.(?:txt|md|rst))?$", re.I)

def go(*args):
    return subprocess.check_output(["go", *args], text=True)

def dependencies(build_info, go_version):
    lines = build_info.splitlines()
    if not lines or not lines[0].endswith(": " + go_version):
        raise ValueError("binary Go version mismatch")
    result = {}
    for line in lines[1:]:
        fields = line.strip().split("\t")
        if fields[0] == "=>":
            raise ValueError("replaced modules are not supported by release license collection")
        if fields[0] != "dep":
            continue
        if len(fields) != 4 or not fields[3].startswith("h1:") or not fields[2].startswith("v"):
            raise ValueError("unidentified linked module")
        key = (fields[1], fields[2])
        if key in result and result[key] != fields[3]:
            raise ValueError("conflicting module checksum")
        result[key] = fields[3]
    return result

def check_module(info, module, version, checksum, sums):
    if info.get("Error") or (info.get("Path"), info.get("Version"), info.get("Sum")) != (module, version, checksum):
        raise ValueError("module identity mismatch: " + module)
    if not info.get("Dir") or f"{module} {version} {checksum}" not in sums or f"{module} {version}/go.mod {info.get('GoModSum')}" not in sums:
        raise ValueError("module checksum absent from go.sum: " + module)

def documents(root):
    found = {}
    root = root.resolve(strict=True)
    for path in sorted(root.rglob("*")):
        if not LEGAL.fullmatch(path.name) or path.is_symlink() or not path.is_file():
            continue
        if not path.resolve().is_relative_to(root):
            raise ValueError("legal document escaped source root")
        if not 0 < path.stat().st_size <= 2_000_000:
            raise ValueError("invalid legal document size")
        data = path.read_bytes()
        data.decode("utf-8")  # preserve original bytes, reject unreviewed binary data
        found[path.relative_to(root).as_posix()] = data
    if not any("/" not in name and re.match(r"^(LICEN[CS]E|COPYING)(?:\.|$)", name, re.I) for name in found):
        raise ValueError("missing root license: " + str(root))
    return found

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin-dir", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--react-preview", action="store_true", help="collect only the two opt-in Console commands")
    args = parser.parse_args()
    go_version = go("env", "GOVERSION").strip()
    if not re.fullmatch(r"go[0-9]+\.[0-9]+(?:\.[0-9]+)?", go_version):
        raise ValueError("unsupported Go version")
    sums = set(Path("go.sum").read_text().splitlines())
    modules = {}
    for binary in (("ccp-demo", "ccp-console") if args.react_preview else BINARIES):
        path = args.bin_dir / binary
        if path.is_symlink() or not path.is_file():
            raise ValueError("missing built binary: " + binary)
        for key, checksum in dependencies(go("version", "-m", str(path)), go_version).items():
            if key in modules and modules[key] != checksum:
                raise ValueError("inconsistent linked dependency across binaries")
            modules[key] = checksum
    if not modules:
        raise ValueError("no linked third-party modules found")
    groups = {}
    def add(label, root):
        for name, data in documents(root).items():
            digest = hashlib.sha256(data).hexdigest()
            entry = groups.setdefault(digest, (data, []))
            if entry[0] != data:
                raise ValueError("conflicting legal document digest")
            entry[1].append(label + " " + name)
    for (module, version), checksum in sorted(modules.items()):
        info = json.loads(go("mod", "download", "-json", module + "@" + version))
        check_module(info, module, version, checksum, sums)
        add(module + "@" + version, Path(info["Dir"]))
    # Check cache integrity again after download; source go.sum must remain unchanged.
    subprocess.run(["go", "mod", "verify"], check=True)
    if set(Path("go.sum").read_text().splitlines()) != sums:
        raise ValueError("go.sum changed during legal document collection")
    add("Go " + go_version, Path(go("env", "GOROOT").strip()))
    count = sum(len(labels) for _, labels in groups.values())
    with args.output.open("xb") as out:
        out.write(("CCP third-party license and attribution collection\n"
                   "Go toolchain: " + go_version + "\n"
                   "Linked modules: " + str(len(modules)) + "\n"
                   "Document paths: " + str(count) + "\n"
                   "Identical texts are grouped by SHA256. Toolchain files are included conservatively;\n"
                   "not every toolchain component is linked. This inventory is not legal clearance.\n"
                   "Third-party terms remain distinct from the CCP project LICENSE.\n\n").encode())
        for digest, (data, labels) in sorted(groups.items()):
            out.write(("=" * 72 + "\nSHA256: " + digest + "\n" + "\n".join(sorted(labels)) + "\n--- original text ---\n").encode())
            out.write(data)
            out.write(b"\n\n")
    print(f"release_license_collection=PASS modules={len(modules)} documents={count} unique_texts={len(groups)} legal_approval=false")

if __name__ == "__main__":
    main()
