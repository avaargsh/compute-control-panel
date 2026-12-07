"""Run the actual Docker Demo smoke recipe with a deterministic HTTP producer."""
import os
import subprocess
import textwrap
import unittest
from pathlib import Path


WORKFLOW = Path(__file__).resolve().parents[1] / "workflows" / "docker-demo.yml"

# The body starts with the required marker and exceeds the pipe buffer. A
# producer observes the same early-close write error as curl (exit 23).
# Mock only Docker, curl, and retry sleep; use the workflow's real Bash checks.
MOCK_SERVICES = r'''
docker() { return 0; }
sleep() { return 0; }
curl() {
    case "$*" in
        *http://127.0.0.1:8081/api/v1/observations)
            if [[ "$DEMO_CASE" == wrong_observations ]]; then
                printf '%s' '{"data_mode":"live","source":"synthetic/demo"}'
            else
                printf '%s' '{"data_mode":"demo","source":"synthetic/demo"}'
            fi
            ;;
        *http://127.0.0.1:8081/)
            python3 - "$DEMO_CASE" <<'PYTHON'
import os
import sys

case = sys.argv[1]
marker = "模拟数据 · 非真实 GPU 监控" if case != "missing_marker" else "wrong page"
try:
    sys.stdout.buffer.write(marker.encode("utf-8") + b"\n" + b"x" * (2 * 1024 * 1024))
    sys.stdout.buffer.flush()
except BrokenPipeError:
    os._exit(23)
if case == "transport_error":
    sys.exit(23)
PYTHON
            ;;
        *) return 2 ;;
    esac
}
'''


class DockerDemoSmokeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        workflow = WORKFLOW.read_text(encoding="utf-8")
        step = workflow.split("      - name: Serve the synthetic Demo on the host loopback\n", 1)[1]
        step = step.split("\n      - name:", 1)[0]
        cls.recipe = textwrap.dedent(step.split("        run: |\n", 1)[1])
        assert "set -euo pipefail" in cls.recipe

    def run_smoke(self, case):
        return subprocess.run(
            ["bash", "-c", MOCK_SERVICES + "\n" + self.recipe],
            env=dict(os.environ, DEMO_CASE=case),
            capture_output=True,
            text=True,
            timeout=10,
            check=False,
        )

    def test_complete_large_html_response_passes(self):
        result = self.run_smoke("valid")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_missing_demo_marker_is_rejected(self):
        result = self.run_smoke("missing_marker")
        self.assertNotEqual(result.returncode, 0)

    def test_transport_error_is_rejected_even_with_matching_html(self):
        result = self.run_smoke("transport_error")
        self.assertEqual(result.returncode, 23)

    def test_non_demo_observation_is_rejected(self):
        result = self.run_smoke("wrong_observations")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("observations body", result.stderr)


if __name__ == "__main__":
    unittest.main()
