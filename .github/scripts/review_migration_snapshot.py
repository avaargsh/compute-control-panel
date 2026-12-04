"""Read-only manual migration review; never checks out a pull request."""
import json
import os
import re
import subprocess
import sys

from check_migration_compat import _github_tree, _migration_index, find_conflicts

SHA = re.compile(r"[0-9a-f]{40}")
REPO = re.compile(r"[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*")
PR_NUMBER = re.compile(r"[1-9][0-9]{0,8}")


def gh_get(path):
    return json.loads(subprocess.run(
        ["gh", "api", "--method", "GET", path], text=True,
        check=True, capture_output=True, timeout=30,
    ).stdout)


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
        if pr["base"]["repo"]["full_name"].lower() != repo.lower():
            raise ValueError("PR base repository mismatch")
        head = pr["head"]
        if head["sha"] != expected_head:
            raise ValueError("PR head does not match the requested SHA")
        source = (head["repo"] or {}).get("full_name", "")
        if not REPO.fullmatch(source):
            raise ValueError("PR source repository is invalid or unavailable")
        if get(main_path)["commit"]["sha"] != trusted_main:
            raise ValueError("main moved; dispatch again against current main")
        return source

    source = require_snapshot()
    main_files = tree(repo, trusted_main)
    head_files = tree(source, expected_head)
    if not _migration_index(main_files):
        raise ValueError("trusted main has no recognized migrations")
    problems = find_conflicts(main_files, head_files)
    # The inherited compatibility check treats version intersections only;
    # a manual review must also flag deletion of an applied main version.
    removed = sorted(_migration_index(main_files).keys() - _migration_index(head_files).keys())
    problems.extend(f"applied main migration version {v} is missing from PR head" for v in removed)
    if require_snapshot() != source:
        raise ValueError("PR source repository changed")
    return {
        "assessment": "manual_advisory_only",
        "pr": int(pr_number), "main_sha": trusted_main, "head_sha": expected_head,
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
