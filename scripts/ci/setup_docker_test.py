"""Provisioning failure/lock regressions: never invokes apt, sudo or Docker."""
from contextlib import ExitStack, contextmanager, redirect_stderr, redirect_stdout
import copy
import io
import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import setup_docker as setup


class DockerSetup(unittest.TestCase):
    def key_listing(self, fingerprint=setup.KEY_FINGERPRINT):
        return "pub:-:4096:1:8D81803C0EBFCD88:0:0::-:::scSC::::::23::0:\nfpr:::::::::"+fingerprint+":\n"

    def test_full_primary_fingerprint_accepts_expected_key_with_subkeys(self):
        listing = self.key_listing()+"uid:::::::::Docker Release:\nsub:-:4096:1:1234567890ABCDEF:\nfpr:::::::::"+"A"*40+":\n"
        setup.verify_key_fingerprint(listing)

    def test_wrong_missing_or_ambiguous_fingerprint_is_rejected(self):
        wrong = "A"+setup.KEY_FINGERPRINT[1:]  # Same suffix/key ID, different full identity.
        for listing in (self.key_listing(wrong), "", "fpr:::::::::"+setup.KEY_FINGERPRINT+":\n",
                        "pub:-:4096:1:8D81803C0EBFCD88:\nfpr::truncated",
                        self.key_listing("prefix"+setup.KEY_FINGERPRINT),
                        self.key_listing(setup.KEY_FINGERPRINT[-16:]),
                        self.key_listing(wrong)+"sub:-:4096:1:1234567890ABCDEF:\nfpr:::::::::"+setup.KEY_FINGERPRINT+":\n",
                        self.key_listing()+self.key_listing(wrong),
                        self.key_listing()+"sec:-:4096:1:1234567890ABCDEF:\nfpr:::::::::"+wrong+":\n"):
            with self.subTest(listing=listing), self.assertRaises(RuntimeError):
                setup.verify_key_fingerprint(listing)

    def test_captured_command_error_remains_visible_and_fails(self):
        error = subprocess.CalledProcessError(1, ["docker","version"], output="Client information", stderr="daemon permission denied")
        stdout, stderr = io.StringIO(), io.StringIO()
        with patch.object(setup.subprocess, "run", side_effect=error), redirect_stdout(stdout), redirect_stderr(stderr):
            with self.assertRaises(subprocess.CalledProcessError):
                setup.command(["docker","version"], capture_output=True)
        self.assertIn("Client information", stdout.getvalue())
        self.assertIn("daemon permission denied", stderr.getvalue())

    def test_local_or_unsupported_hosts_rejected_before_privileged_commands(self):
        hosted = {"GITHUB_ACTIONS":"true", "RUNNER_ENVIRONMENT":"github-hosted",
                  "RUNNER_OS":"Linux", "RUNNER_ARCH":"X64"}
        for changes in ({"GITHUB_ACTIONS":"false"}, {"RUNNER_ENVIRONMENT":"self-hosted"}, {"RUNNER_ARCH":"ARM64"}):
            with self.subTest(changes=changes), patch.dict(setup.os.environ, {**hosted, **changes}, clear=True), patch.object(setup, "command") as command:
                with self.assertRaises(RuntimeError):
                    setup.require_hosted_runner()
                command.assert_not_called()
        with patch.dict(setup.os.environ, hosted, clear=True), patch.object(setup.platform, "freedesktop_os_release", return_value={"ID":"arch"}), patch.object(setup, "command") as command:
            with self.assertRaises(RuntimeError):
                setup.require_hosted_runner()
            command.assert_not_called()

    def test_lock_requires_exact_official_compatible_versions(self):
        spec = setup.load_spec()
        for mutate in (lambda s:s.update(repository="https://untrusted.example"),
                       lambda s:s["packages"].update({"docker-ce":"latest"}),
                       lambda s:s["packages"].update({"docker-ce-cli":"5:28.0.4-1~ubuntu.24.04~noble"}),
                       lambda s:s["packages"].pop("containerd.io"),
                       lambda s:s.update(engine="28.0.4")):
            other = copy.deepcopy(spec)
            mutate(other)
            with self.subTest(lock=other), patch.object(setup.json, "loads", return_value=other), self.assertRaises(RuntimeError):
                setup.load_spec()

    @contextmanager
    def runner(self, directory, *, fail_install=False, fail_restart=False, versions=None, package_error=False, compose="5.7.0", fingerprint=setup.KEY_FINGERPRINT):
        spec = setup.load_spec()
        calls = []
        def invoke(args, **_kwargs):
            calls.append(args)
            if fail_install and "apt-get" in args and "install" in args:
                raise subprocess.CalledProcessError(100, args)
            if fail_restart and args == ["sudo", "systemctl", "restart", "containerd.service", "docker.service"]:
                raise subprocess.CalledProcessError(1, args)
            output = ""
            if args[0] == "gpg" and "--show-keys" in args:
                output = self.key_listing(fingerprint)
            elif args[0] == "dpkg-query":
                output = "".join(k+"="+v+"\n" for k,v in spec["packages"].items())
                if package_error:
                    output = output.replace("29.9.3", "28.0.4")
            elif args[:2] == ["/usr/bin/docker", "version"]:
                output = json.dumps(versions or {"Client":{"Version":"29.9.3"},"Server":{"Version":"29.9.3"}})
            elif args[:3] == ["/usr/bin/docker", "compose", "version"]:
                output = compose
            elif args[:3] == ["/usr/bin/docker", "buildx", "version"]:
                output = "github.com/docker/buildx v0.38.1 test-commit"
            return subprocess.CompletedProcess(args, 0, stdout=output)
        def status(args, **_kwargs):
            return subprocess.CompletedProcess(args, 0 if args[-1] == "docker.io" else 1,
                                               stdout="installed" if args[-1] == "docker.io" else "")
        env = {"RUNNER_TEMP":str(directory), "GITHUB_ENV":str(directory/"env"), "GITHUB_PATH":str(directory/"path")}
        with ExitStack() as stack:
            stack.enter_context(patch.dict(setup.os.environ, env))
            stack.enter_context(patch.object(setup, "require_hosted_runner"))
            stack.enter_context(patch.object(setup, "command", side_effect=invoke))
            stack.enter_context(patch.object(setup.subprocess, "run", side_effect=status))
            yield calls

    def test_wrong_fingerprint_stops_before_any_privileged_command(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with self.runner(root, fingerprint="A"+setup.KEY_FINGERPRINT[1:]) as calls, self.assertRaises(RuntimeError):
                setup.setup()
            self.assertTrue(any("--show-keys" in c and "--with-colons" in c for c in calls))
            self.assertFalse(any(c[0] == "sudo" or "--dearmor" in c for c in calls))
            self.assertFalse((root/"env").exists())

    def test_repeated_setup_reinstalls_only_locked_packages_and_checks_daemon(self):
        with tempfile.TemporaryDirectory(prefix="gce-docker-setup-test-") as directory:
            root = Path(directory)
            with self.runner(root) as calls:
                setup.setup()
                setup.setup()
            installs = [c for c in calls if "apt-get" in c and "install" in c]
            self.assertEqual(len(installs), 2)
            check = next(i for i,c in enumerate(calls) if "--show-keys" in c)
            privileged = next(i for i,c in enumerate(calls) if c[0] == "sudo")
            self.assertLess(check, privileged)
            pins = [k+"="+v for k,v in setup.load_spec()["packages"].items()]
            for call in installs:
                self.assertIn("--reinstall", call)
                self.assertIn("--allow-change-held-packages", call)
                self.assertEqual(call[-5:], pins)
                self.assertIn("Dir::Etc::sourcelist="+setup.SOURCE, call)
            self.assertTrue(any("remove" in c and "docker.io" in c for c in calls))
            self.assertFalse(any("purge" in c or "/var/lib/docker" in c for c in calls))
            self.assertIn(["sudo","systemctl","restart","containerd.service","docker.service"], calls)
            self.assertEqual((root/"gce-docker-bin/docker").readlink(), Path("/usr/bin/docker"))
            self.assertIn("DOCKER_HOST=unix:///var/run/docker.sock", (root/"env").read_text())
            self.assertEqual(json.loads((root/"gce-docker-config/config.json").read_text())["cliPluginsExtraDirs"], ["/usr/libexec/docker/cli-plugins"])

    def test_install_failure_stops_before_guard_or_environment_exports(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with self.runner(root, fail_install=True) as calls, self.assertRaises(subprocess.CalledProcessError):
                setup.setup()
            self.assertFalse(any(c[0] == "/usr/bin/docker" for c in calls))
            self.assertFalse((root/"env").exists())

    def test_restart_failure_collects_evidence_and_remains_fatal(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with self.runner(root, fail_restart=True) as calls, patch.object(setup, "restart_diagnostics") as diagnostics:
                with self.assertRaises(subprocess.CalledProcessError) as failure:
                    setup.setup()
            self.assertEqual(failure.exception.returncode, 1)
            diagnostics.assert_called_once_with()
            self.assertEqual(sum(c[:3] == ["sudo", "systemctl", "restart"] for c in calls), 1)
            self.assertFalse(any(c[0] == "/usr/bin/docker" for c in calls))
            self.assertFalse((root/"env").exists())

    def test_restart_diagnostics_covers_services_journal_and_sockets(self):
        results = [subprocess.CompletedProcess(["status"], 3, stdout="docker failed\n", stderr=""),
                   subprocess.TimeoutExpired(["show"], 20),
                   subprocess.CompletedProcess(["journal"], 0, stdout="daemon error\n", stderr=""),
                   subprocess.CompletedProcess(["ls"], 1, stdout="", stderr="socket missing\n")]
        stdout, stderr = io.StringIO(), io.StringIO()
        with patch.object(setup.subprocess, "run", side_effect=results) as run, redirect_stdout(stdout), redirect_stderr(stderr):
            setup.restart_diagnostics()
        calls = [call.args[0] for call in run.call_args_list]
        self.assertEqual(len(calls), 4)
        self.assertIn("docker.socket", calls[0])
        self.assertIn("ExecMainStatus", calls[1])
        self.assertIn("journalctl", calls[2])
        self.assertIn("/run/docker.sock", calls[3])
        self.assertIn("docker failed", stdout.getvalue())
        self.assertIn("daemon error", stdout.getvalue())
        self.assertIn("socket missing", stderr.getvalue())

    def test_old_client_or_stale_daemon_cannot_pass_setup(self):
        for side in ("Client", "Server"):
            versions = {"Client":{"Version":"29.9.3"},"Server":{"Version":"29.9.3"}}
            versions[side]["Version"] = "28.0.4"
            with self.subTest(side=side), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                with self.runner(root, versions=versions), self.assertRaises(RuntimeError):
                    setup.setup()
                self.assertFalse((root/"env").exists())

    def test_package_or_shadowed_plugin_mismatch_is_an_error(self):
        for options in ({"package_error":True}, {"compose":"2.35.0"}):
            with self.subTest(options=options), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                with self.runner(root, **options), self.assertRaises(RuntimeError):
                    setup.setup()
                self.assertFalse((root/"env").exists())

    def test_all_docker_jobs_use_shared_setup_and_conditional_artifact_upload(self):
        for file, names in (("ci.yml", ("postgres","browser","container")),
                            ("security.yml", ("audit",)), ("release.yml", ("candidate",))):
            text = (setup.ROOT/".github/workflows"/file).read_text()
            jobs = dict(re.findall(r"^  ([\w-]+):\n(.*?)(?=^  [\w-]+:\n|\Z)", text.split("jobs:\n",1)[1], re.M|re.S))
            for name in names:
                self.assertIn("uses: ./.github/actions/setup-docker", jobs[name])
                self.assertNotIn("run: python3 scripts/ci/docker_guard.py", jobs[name])
            for upload in text.split("uses: actions/upload-artifact@")[1:]:
                self.assertIn("always() && hashFiles(", upload)
                self.assertIn("if-no-files-found: error", upload)
            self.assertNotIn("continue-on-error", text)
        action = (setup.ROOT/".github/actions/setup-docker/action.yml").read_text()
        self.assertLess(action.index("setup_docker.py"), action.index("docker_guard.py"))
        self.assertIn("set -euo pipefail", action)


if __name__ == "__main__":
    unittest.main()
