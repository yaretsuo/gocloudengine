"""Mirror selection fixtures; these tests never invoke sudo or APT."""
from pathlib import Path
import tempfile
import unittest

from playwright_apt import select_official_mirror

ROOT = Path(__file__).resolve().parents[2]


class PlaywrightAPT(unittest.TestCase):
    def test_workflow_selects_mirror_before_playwright_apt(self):
        workflow = (ROOT / ".github/workflows/ci.yml").read_text()
        self.assertLess(workflow.index("run: sudo python3 scripts/ci/playwright_apt.py"),
                        workflow.index("python -m playwright install-deps chromium"))
        self.assertLess(workflow.index("python -m playwright install-deps chromium"),
                        workflow.index("python -m playwright install chromium"))
        self.assertIn("python test/acceptance/b7_e2e.py", workflow)

    def fixture(self, root, uri):
        sources = root / "ubuntu.sources"
        sources.write_text("Types: deb\nURIs: " + uri + "\nSuites: noble noble-updates\n"
                           "Components: main universe\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n")
        mirrors = root / "apt-mirrors.txt"
        mirrors.write_text("http://azure.archive.ubuntu.com/ubuntu/\tpriority:1\n"
                           "https://archive.ubuntu.com/ubuntu/\tpriority:2\n"
                           "https://security.ubuntu.com/ubuntu/\tpriority:3\n")
        return sources, mirrors

    def test_runner_mirror_list_selects_official_before_apt(self):
        with tempfile.TemporaryDirectory() as directory:
            sources, mirrors = self.fixture(Path(directory), "mirror+file:" + directory + "/apt-mirrors.txt")
            original_sources = sources.read_text()
            select_official_mirror(sources, mirrors)
            self.assertEqual(sources.read_text(), original_sources)
            self.assertEqual(mirrors.read_text(),
                             "https://archive.ubuntu.com/ubuntu/\tpriority:2\n"
                             "https://security.ubuntu.com/ubuntu/\tpriority:3\n")
            select_official_mirror(sources, mirrors)  # Idempotent on a reused runner.

    def test_direct_azure_source_changes_only_uri(self):
        with tempfile.TemporaryDirectory() as directory:
            sources, mirrors = self.fixture(Path(directory), "http://azure.archive.ubuntu.com/ubuntu/")
            original_mirrors = mirrors.read_text()
            select_official_mirror(sources, mirrors)
            self.assertIn("URIs: https://archive.ubuntu.com/ubuntu/\n", sources.read_text())
            self.assertIn("Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n", sources.read_text())
            self.assertEqual(mirrors.read_text(), original_mirrors)
            select_official_mirror(sources, mirrors)

    def test_missing_official_mirror_or_signature_fails_without_edits(self):
        for invalid in ("mirror", "signature", "wrong_key", "trusted", "unsigned_stanza", "unrecognized", "source"):
            with self.subTest(invalid=invalid), tempfile.TemporaryDirectory() as directory:
                sources, mirrors = self.fixture(Path(directory), "mirror+file:" + directory + "/apt-mirrors.txt")
                if invalid == "mirror":
                    mirrors.write_text("http://azure.archive.ubuntu.com/ubuntu/\tpriority:1\n")
                elif invalid == "signature":
                    sources.write_text(sources.read_text().replace("Signed-By:", "Unsigned-By:"))
                elif invalid == "wrong_key":
                    sources.write_text(sources.read_text().replace("ubuntu-archive-keyring.gpg", "other-keyring.gpg"))
                elif invalid == "trusted":
                    sources.write_text(sources.read_text() + "Trusted: yes\n")
                elif invalid == "unsigned_stanza":
                    sources.write_text(sources.read_text() +
                                       "\n \nTypes: deb\nURIs: https://security.ubuntu.com/ubuntu/\nSuites: noble-security\n")
                elif invalid == "unrecognized":
                    mirrors.write_text(mirrors.read_text() + "https://untrusted.example/ubuntu/\tpriority:0\n")
                else:
                    sources.write_text(sources.read_text().replace("mirror+file:", "https://untrusted.example/"))
                before = (sources.read_text(), mirrors.read_text())
                with self.assertRaises(ValueError):
                    select_official_mirror(sources, mirrors)
                self.assertEqual((sources.read_text(), mirrors.read_text()), before)


if __name__ == "__main__":
    unittest.main()
