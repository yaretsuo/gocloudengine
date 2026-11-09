"""A stale successful report must not turn a failed linter invocation green."""
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import lint


class LintEvidence(unittest.TestCase):
    def test_old_report_cannot_mask_missing_output(self):
        with tempfile.TemporaryDirectory(prefix='gce-lint-test-') as directory:
            root = Path(directory)
            report = root/'artifacts/lint/full.json'
            report.parent.mkdir(parents=True)
            report.write_text(json.dumps({'Issues':[]}))
            with patch.object(lint,'ROOT',root), patch.object(lint,'install',return_value=Path('/unused')):
                with patch.object(lint.subprocess,'run',return_value=subprocess.CompletedProcess([],1)):
                    with self.assertRaises(RuntimeError):
                        lint.run()
            self.assertFalse(report.exists())


class LintRatchet(unittest.TestCase):
    def run_report(self, actual, baseline):
        with tempfile.TemporaryDirectory(prefix='gce-lint-ratchet-') as directory:
            root = Path(directory)
            config = root/'scripts/ci/lint-baseline.json'
            config.parent.mkdir(parents=True)
            config.write_text(json.dumps({'issues':[lint.key(item) for item in baseline]}))
            def invoke(*_args, **_kwargs):
                (root/'artifacts/lint/full.json').write_text(json.dumps({'Issues':actual}))
                return subprocess.CompletedProcess([],1 if actual else 0)
            with patch.object(lint,'ROOT',root), patch.object(lint,'install',return_value=Path('/unused')), patch.object(lint.subprocess,'run',side_effect=invoke):
                lint.run()

    def test_new_issue_is_not_hidden_by_existing_debt(self):
        known={'Pos':{'Filename':'old.go'},'FromLinter':'errcheck','Text':'unchecked','SourceLines':['defer f.Close()']}
        fresh={**known,'Pos':{'Filename':'new.go'}}
        with self.assertRaises(SystemExit) as exit:
            self.run_report([known,fresh],[known])
        self.assertEqual(exit.exception.code,1)

    def test_duplicate_issue_above_baseline_count_fails(self):
        known={'Pos':{'Filename':'old.go'},'FromLinter':'errcheck','Text':'unchecked','SourceLines':['defer f.Close()']}
        with self.assertRaises(SystemExit):
            self.run_report([known,known],[known])

    def test_reduction_cannot_offset_another_new_issue(self):
        known={'Pos':{'Filename':'old.go'},'FromLinter':'errcheck','Text':'unchecked','SourceLines':['defer f.Close()']}
        with self.assertRaises(SystemExit):
            self.run_report([{**known,'Text':'different finding'}],[known])


if __name__ == '__main__':
    unittest.main()
