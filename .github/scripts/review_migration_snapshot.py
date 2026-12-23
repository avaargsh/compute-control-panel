"""Read-only manual migration review; never checks out a pull request."""
import json
import os
import re
import subprocess
import sys
from urllib.parse import quote

from check_migration_compat import MIGRATION_PATH, _github_tree, _migration_index, find_conflicts

SHA = re.compile(r"[0-9a-f]{40}")
REPO = re.compile(r"[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*")
PR_NUMBER = re.compile(r"[1-9][0-9]{0,8}")


def gh_get(path):
    return json.loads(subprocess.run(
        ["gh", "api", "--method", "GET", path], text=True,
        check=True, capture_output=True, timeout=30,
    ).stdout)


def migration_tree_problems(label, entries):
    """Mirror the top-level migration loader without trusting checkout or symlinks."""
    problems = []
    versions = set()
    for entry in entries:
        path = entry.get("path")
        if not isinstance(path, str) or not path.startswith("migrations/"):
            continue
        name = path.removeprefix("migrations/")
        if "/" in name or not name.endswith(".sql"):
            continue
        match = MIGRATION_PATH.fullmatch(path)
        if not match:
            problems.append(f"{label}: invalid migration file name {path}")
            continue
        if entry.get("type") != "blob" or entry.get("mode") not in ("100644", "100755"):
            problems.append(f"{label}: migration is not a regular Git file: {path}")
            continue
        sha = entry.get("sha")
        if not isinstance(sha, str) or not SHA.fullmatch(sha):
            problems.append(f"{label}: invalid migration blob SHA for {path}")
            continue
        versions.add(int(match.group(1)))
    if sorted(versions) != list(range(1, len(versions) + 1)):
        problems.append(f"{label}: migration versions must be contiguous from 0001")
    return problems


def review(repo, pr_number, expected_head, trusted_main, *, get=gh_get, tree=_github_tree):
    if not REPO.fullmatch(repo) or not PR_NUMBER.fullmatch(pr_number):
        raise ValueError("invalid repository or PR number")
    if not SHA.fullmatch(expected_head) or not SHA.fullmatch(trusted_main):
        raise ValueError("full lowercase head and main SHAs are required")
    path = f"repos/{repo}/pulls/{pr_number}"
    main_path = f"repos/{repo}/branches/main"

    def require_snapshot():
        pr = get(path)
        if pr["number"] != int(pr_number) or pr["state"] != "open":
            raise ValueError("expected an open PR")
        base = pr["base"]
        if base["repo"]["full_name"].lower() != repo.lower():
            raise ValueError("PR base repository mismatch")
        target_ref, target_sha = base.get("ref"), base.get("sha")
        if (not isinstance(target_ref, str) or not target_ref
                or target_ref != target_ref.strip()
                or any(part in ("", ".", "..") for part in target_ref.split("/"))
                or not isinstance(target_sha, str) or not SHA.fullmatch(target_sha)):
            raise ValueError("invalid PR target ref or SHA")
        if target_ref == "main" and target_sha != trusted_main:
            raise ValueError("PR main base does not match trusted main")
        head = pr["head"]
        if head["sha"] != expected_head:
            raise ValueError("PR head does not match the requested SHA")
        source = (head["repo"] or {}).get("full_name", "")
        if not REPO.fullmatch(source):
            raise ValueError("PR source repository is invalid or unavailable")
        if get(main_path)["commit"]["sha"] != trusted_main:
            raise ValueError("main moved; dispatch again against current main")
        if target_ref != "main":
            # PR metadata can lag the actual target branch (including stacked
            # candidates). Bind the live ref independently, on both reads.
            # Encode branch-name characters without treating them as query
            # strings or allowing relative path traversal.
            target_path = f"repos/{repo}/git/ref/heads/{quote(target_ref, safe='/')}"
            live = get(target_path)
            obj = live.get("object")
            if (live.get("ref") != f"refs/heads/{target_ref}"
                    or not isinstance(obj, dict) or obj.get("type") != "commit"
                    or obj.get("sha") != target_sha):
                raise ValueError("live PR target does not match reported base; refresh the PR")
        return source, target_ref, target_sha

    source, target_ref, target_sha = require_snapshot()
    main_files = tree(repo, trusted_main)
    head_files = tree(source, expected_head)
    if not _migration_index(main_files):
        raise ValueError("trusted main has no recognized migrations")
    problems = migration_tree_problems("main", main_files)
    problems.extend(migration_tree_problems("PR head", head_files))
    problems.extend(find_conflicts(main_files, head_files))
    # The inherited compatibility check treats version intersections only;
    # a manual review must also flag deletion of an applied main version.
    removed = sorted(_migration_index(main_files).keys() - _migration_index(head_files).keys())
    problems.extend(f"applied main migration version {v} is missing from PR head" for v in removed)
    final_source, final_ref, final_sha = require_snapshot()
    if final_source != source:
        raise ValueError("PR source repository changed")
    if (final_ref, final_sha) != (target_ref, target_sha):
        raise ValueError("PR target changed; review the new snapshot")
    return {
        "assessment": "manual_advisory_only",
        "pr": int(pr_number), "main_sha": trusted_main, "head_sha": expected_head,
        "source_repository": source, "target_ref": target_ref, "target_sha": target_sha,
        "migration_versions_main": len(_migration_index(main_files)),
        "migration_versions_head": len(_migration_index(head_files)),
        "status": "FAIL" if problems else "PASS", "problems": problems,
    }


def main():
    if os.environ.get("GITHUB_REF") != "refs/heads/main":
        print("Ref must be trusted main", file=sys.stderr)
        return 1
    try:
        receipt = review(os.environ["GITHUB_REPOSITORY"], os.environ["REQUEST_PR"],
                         os.environ["REQUEST_HEAD"], os.environ["GITHUB_SHA"])
    except (KeyError, AttributeError, TypeError, ValueError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"Manual migration review unavailable: {error}", file=sys.stderr)
        return 1
    print(json.dumps(receipt, sort_keys=True))
    return int(receipt["status"] != "PASS")


if __name__ == "__main__":
    sys.exit(main())
