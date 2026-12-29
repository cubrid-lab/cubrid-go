import subprocess
import sys
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("ci_scope.py")


def scope(*paths):
    data = b"".join(p.encode() + b"\0" for p in paths)
    return subprocess.run([sys.executable, str(SCRIPT)], input=data, capture_output=True, check=True).stdout.decode().strip()


class ScopeTest(unittest.TestCase):
    def test_documentation(self):
        for paths in (["README.md"], ["CHANGELOG.md", "ROADMAP.md"], ["docs/API_REFERENCE.md"],
                      ["docs/adr/0001-release-governance.md", "docs/releases/v0.3.0.md"], ["docs/images/flow.svg"]):
            self.assertEqual(scope(*paths), "docs_only=true", paths)

    def test_everything_else_runs_all_tests(self):
        for path in ("conn.go", "conn_test.go", "go.mod", "dialector/go.sum", "Makefile", "docker-compose.yml",
                     ".release-please-manifest.json", "testdata/sessions/basic.session", ".github/workflows/ci.yml",
                     ".github/PULL_REQUEST_TEMPLATE.md", "AGENTS.md", "CLAUDE.md", "CONTRIBUTING.md", "SECURITY.md",
                     "docs/RELEASE_POLICY.md", "docs/RELEASE_PROCESS.md", "docs/DEVELOPMENT_SETUP.md",
                     "docs/example.go", "docs/run.sh", "scripts/ci_scope.py", "scripts/live_tests.sh",
                     "dialector/README.md", "other.md", "docs/../go.mod", "docs/a.md\n"):
            self.assertEqual(scope(path), "docs_only=false", path)
            self.assertEqual(scope("README.md", path), "docs_only=false", path)

    def test_no_paths(self):
        self.assertEqual(scope(), "docs_only=false")


if __name__ == "__main__":
    unittest.main()
