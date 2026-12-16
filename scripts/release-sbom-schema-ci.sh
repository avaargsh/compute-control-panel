#!/usr/bin/env bash
# CI-only schema validation; the external checkout is data, never executed.
set -euo pipefail
[[ "$#" -eq 1 ]]
sbom="$1"
source_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
schema_commit=e833d732337dd33aceb45ff1991f896796f1e5e7
git init -q "$work/spec"
git -C "$work/spec" fetch --no-tags --depth=1 https://github.com/CycloneDX/specification.git "$schema_commit"
[[ "$(git -C "$work/spec" rev-parse FETCH_HEAD)" == "$schema_commit" ]]
mkdir "$work/schema"
for name in bom-1.6.schema.json spdx.schema.json jsf-0.82.schema.json; do
  git -C "$work/spec" show "FETCH_HEAD:schema/$name" > "$work/schema/$name"
done
python3 -m venv "$work/venv"
# Pin the complete validator environment; do not build third-party sources.
"$work/venv/bin/python" -m pip install --disable-pip-version-check --only-binary=:all: --no-deps \
  'jsonschema==4.26.0' 'jsonschema-specifications==2025.9.1' 'attrs==26.1.0' \
  'referencing==0.37.0' 'rpds-py==2026.9.1' 'typing-extensions==4.16.0' >&2
"$work/venv/bin/python" -m pip check >&2
"$work/venv/bin/python" -B "$source_dir/test-validate-sbom-schema.py" "$work/schema" >&2
"$work/venv/bin/python" -B "$source_dir/validate-sbom-schema.py" --schema-dir "$work/schema" "$sbom"
