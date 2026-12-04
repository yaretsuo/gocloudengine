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

    def test_runner_mirror_list_is_replaced_by_fixed_https_source(self):
        with tempfile.TemporaryDirectory() as directory:
            sources, mirrors = self.fixture(Path(directory), "mirror+file:" + directory + "/apt-mirrors.txt")
            original_sources = sources.read_text()
            original_mirrors = mirrors.read_text()
            select_official_mirror(sources, mirrors)
            selected = original_sources.replace(f"mirror+file:{mirrors}", "https://archive.ubuntu.com/ubuntu/")
            self.assertEqual(sources.read_text(), selected)
            self.assertEqual(mirrors.read_text(), original_mirrors)
            select_official_mirror(sources, mirrors)  # Idempotent on a reused runner.
            self.assertEqual(sources.read_text(), selected)

    def test_runner_mirror_contents_are_irrelevant(self):
        for contents in (None, "# Azure-only mirror list\nhttp://azure.archive.ubuntu.com/ubuntu/\n",
                         "https://untrusted.example.invalid/ubuntu/\tpriority:1\n"):
            with self.subTest(contents=contents), tempfile.TemporaryDirectory() as directory:
                sources, mirrors = self.fixture(Path(directory), "mirror+file:" + directory + "/apt-mirrors.txt")
                if contents is None:
                    mirrors.unlink()
                else:
                    mirrors.write_text(contents)
                select_official_mirror(sources, mirrors)
                self.assertIn("URIs: https://archive.ubuntu.com/ubuntu/\n", sources.read_text())
                self.assertNotIn("mirror+file:", sources.read_text())

    def test_security_and_archive_stanzas_keep_suites_and_keyring(self):
        with tempfile.TemporaryDirectory() as directory:
            sources, mirrors = self.fixture(Path(directory), "http://archive.ubuntu.com/ubuntu")
            sources.write_text(sources.read_text() + "\n# Ubuntu security updates\nTypes: deb\n"
                               "uRiS:\n http://security.ubuntu.com/ubuntu/\nSuites: noble-security\n"
                               "Components: main\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n")
            select_official_mirror(sources, mirrors)
            self.assertEqual(sources.read_text(),
                             "Types: deb\nURIs: https://archive.ubuntu.com/ubuntu/\nSuites: noble noble-updates\n"
                             "Components: main universe\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n"
                             "\n# Ubuntu security updates\nTypes: deb\nURIs: https://security.ubuntu.com/ubuntu/\n"
                             "Suites: noble-security\nComponents: main\n"
                             "Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n")

    def test_direct_azure_source_changes_only_uri(self):
        with tempfile.TemporaryDirectory() as directory:
            sources, mirrors = self.fixture(Path(directory), "http://azure.archive.ubuntu.com/ubuntu/")
            original_mirrors = mirrors.read_text()
            select_official_mirror(sources, mirrors)
            self.assertIn("URIs: https://archive.ubuntu.com/ubuntu/\n", sources.read_text())
            self.assertIn("Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n", sources.read_text())
            self.assertEqual(mirrors.read_text(), original_mirrors)
            select_official_mirror(sources, mirrors)

    def test_untrusted_or_unsigned_source_fails_without_edits(self):
        for invalid in ("signature", "wrong_key", "trusted", "unsigned_stanza", "insecure",
                        "weak", "downgrade", "duplicate_key", "unrecognized", "source"):
            with self.subTest(invalid=invalid), tempfile.TemporaryDirectory() as directory:
                sources, mirrors = self.fixture(Path(directory), "mirror+file:" + directory + "/apt-mirrors.txt")
                if invalid == "signature":
                    sources.write_text(sources.read_text().replace("Signed-By:", "Unsigned-By:"))
                elif invalid == "wrong_key":
                    sources.write_text(sources.read_text().replace("ubuntu-archive-keyring.gpg", "other-keyring.gpg"))
                elif invalid == "trusted":
                    sources.write_text(sources.read_text() + "trusted: yes\n")
                elif invalid in ("insecure", "weak", "downgrade"):
                    field = {"insecure": "Allow-Insecure", "weak": "Allow-Weak",
                             "downgrade": "Allow-Downgrade-To-Insecure"}[invalid]
                    sources.write_text(sources.read_text() + field + ": yes\n")
                elif invalid == "duplicate_key":
                    sources.write_text(sources.read_text() + "Signed-By: /etc/apt/keyrings/other.gpg\n")
                elif invalid == "unsigned_stanza":
                    sources.write_text(sources.read_text() +
                                       "\n \nTypes: deb\nURIs: https://security.ubuntu.com/ubuntu/\nSuites: noble-security\n")
                elif invalid == "unrecognized":
                    sources.write_text(sources.read_text().replace("URIs:", "URIs: https://untrusted.example/ubuntu/"))
                else:
                    sources.write_text(sources.read_text().replace("mirror+file:", "https://untrusted.example/"))
                before = (sources.read_text(), mirrors.read_text())
                with self.assertRaises(ValueError):
                    select_official_mirror(sources, mirrors)
                self.assertEqual((sources.read_text(), mirrors.read_text()), before)


if __name__ == "__main__":
    unittest.main()
