#!/usr/bin/env python3
"""Collect scoped Go + actual Vite-bundled npm evidence for an unsigned preview."""
import argparse
import json
from pathlib import Path
import re
import subprocess
from urllib.parse import quote

from importlib.util import spec_from_file_location, module_from_spec

def load_sbom():
    spec = spec_from_file_location("ccp_sbom", Path(__file__).with_name("collect-candidate-sbom.py"))
    module = module_from_spec(spec)
    spec.loader.exec_module(module)
    return module

sbom = load_sbom()
NAMES = ("ccp-demo", "ccp-console")
PACKAGE_PATH = re.compile(r"node_modules/((?:@[a-z0-9._-]+/)?[a-z0-9._-]+)")
ASSET = re.compile(r"assets/[A-Za-z0-9_-]+\.(?:js|css)")

def unique(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key: " + key)
        result[key] = value
    return result

def read_json(path):
    return json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=unique)

def legal_text(path):
    if path.is_symlink() or not path.is_file() or not 0 < path.stat().st_size <= 2_000_000:
        raise ValueError("missing legal text: " + str(path))
    return path.read_text(encoding="utf-8")

def npm_evidence(web):
    lock = read_json(web / "package-lock.json")
    if lock["lockfileVersion"] != 3:
        raise ValueError("expected npm lock v3")
    entries = {}
    for path, meta in lock["packages"].items():
        if not path or (meta.get("dev") is True and path != "node_modules/vite"):
            continue
        match = PACKAGE_PATH.fullmatch(path)
        if not match or meta.get("link") or meta.get("license") != "MIT" or not re.fullmatch(
                r"sha512-[A-Za-z0-9+/]+={0,2}", meta.get("integrity", "")):
            raise ValueError("unsupported frontend package or license: " + path)
        name = match[1]
        installed = web / path
        if installed.is_symlink() or not installed.is_dir():
            raise ValueError("missing installed npm package: " + name)
        actual = read_json(installed / "package.json")
        if (actual.get("name"), actual.get("version"), actual.get("license")) != (
                name, meta["version"], meta["license"]):
            raise ValueError("installed npm identity mismatch: " + name)
        legal = installed / ("LICENSE.md" if name == "vite" else "LICENSE")
        entries[name] = (meta, legal_text(legal))
    if "vite" not in entries or entries["vite"][0].get("dev") is not True:
        raise ValueError("Vite helper license evidence missing")
    observed = {}
    for entry in read_json(web / "dist" / "third-party-licenses.json"):
        name = entry["name"]
        if name in observed or name not in entries or name == "vite":
            raise ValueError("unreviewed or duplicate bundled package: " + name)
        meta, legal = entries[name]
        if (entry.get("version"), entry.get("identifier"), entry.get("text")) != (
                meta["version"], meta["license"], legal.strip()):
            raise ValueError("bundled package license evidence mismatch: " + name)
        observed[name] = entry
    if set(observed) != set(entries) - {"vite"} or not observed:
        raise ValueError("bundled npm packages differ from locked production closure")
    return entries

def collect(payload, web, source):
    info = dict(line.split("=", 1) for line in (payload / "BUILD-INFO.txt").read_text().splitlines())
    if not re.fullmatch(r"[0-9a-f]{40}", source) or info["source_sha"] != source:
        raise ValueError("invalid source identity")
    lock_digest = sbom.sha256(web / "package-lock.json")
    if info["npm_lock_sha256"] != lock_digest:
        raise ValueError("npm lock digest mismatch")
    entries = npm_evidence(web)
    for name in NAMES:
        raw = subprocess.check_output(["go", "version", "-m", str(payload / "bin" / name)], text=True)
        if not re.search(r"(?m)^\s*build\s+-tags=ccp_react$", raw):
            raise ValueError("missing React build tag: " + name)
    root = {"type": "application", "bom-ref": "react-preview:" + source,
            "name": "ccp-react-preview", "version": "react-preview-" + source}
    bom, count = sbom.collect_tree(payload, source, info["arch"], set(Path("go.sum").read_text().splitlines()), root,
        binary_names=NAMES, scope="linked Go modules, Vite-observed locked npm packages and asset hashes",
        npm_lock_sha256=lock_digest, legal_approval="false", signature_verified="false")
    refs = []
    notices = ["CCP React preview npm attribution evidence",
               "Five or more locked runtime packages observed by Vite; Vite distribution legal text",
               "included conservatively for generated helpers. Not legal clearance or a full build graph.", ""]
    for name, (meta, legal) in sorted(entries.items()):
        version = meta["version"]
        ref = "npm:" + name + "@" + version
        refs.append(ref)
        scope = "build-generated helper attribution (conservative)" if name == "vite" else "observed production chunk"
        bom["components"].append({"type": "library", "bom-ref": ref, "name": name, "version": version,
            "purl": "pkg:npm/" + quote(name, safe="/") + "@" + quote(version, safe=""),
            "licenses": [{"license": {"id": meta["license"]}}],
            "properties": sbom.properties(scope=scope, npm_integrity=meta["integrity"])})
        notices.extend(["=" * 72, name + "@" + version + " — " + scope, legal, ""])
    (payload / "THIRD-PARTY-NPM-LICENSES.txt").open("x", encoding="utf-8").write("\n".join(notices))
    dist = web / "dist"
    files = [dist / "index.html", dist / "live.html", *sorted((dist / "assets").iterdir())]
    for path in files:
        relative = path.relative_to(dist).as_posix()
        if relative not in {"index.html", "live.html"} and not ASSET.fullmatch(relative):
            raise ValueError("unexpected embedded build asset: " + relative)
        if path.is_symlink() or not path.is_file() or path.stat().st_size == 0:
            raise ValueError("invalid embedded build asset")
        ref = "frontend:" + relative
        refs.append(ref)
        bom["components"].append({"type": "file", "bom-ref": ref, "name": relative,
            "hashes": sbom.digest_field(sbom.sha256(path)), "properties": sbom.properties(scope="embedded frontend build output")})
    for edge in bom["dependencies"]:
        if edge["ref"] in {"binary:" + name for name in NAMES}:
            edge["dependsOn"].extend(refs)
            edge["dependsOn"].sort()
    with (payload / "SBOM.cdx.json").open("x", encoding="utf-8") as output:
        json.dump(bom, output, indent=2, sort_keys=True)
        output.write("\n")
    print(f"react_preview_sbom=PASS go_modules={count} npm_observed={len(entries)-1} vite_helper=conservative assets={len(files)} legal_approval=false production=false")

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--payload", type=Path, required=True)
    parser.add_argument("--web", type=Path, default=Path("web"))
    parser.add_argument("--source", required=True)
    args = parser.parse_args()
    collect(args.payload, args.web, args.source)
