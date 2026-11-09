import unittest
from docker_guard import validate_versions


class DockerGuard(unittest.TestCase):
    def test_both_client_and_daemon_must_have_fixes(self):
        self.assertEqual(validate_versions({'Client':{'Version':'29.7.0'},'Server':{'Version':'29.9.3'}})['Server'],'29.9.3')
        for side in ('Client','Server'):
            for version in ('28.5.2','29.5.1','29.6.9','29.7.0-rc.1','unknown',''):
                report = {'Client':{'Version':'29.9.3'},'Server':{'Version':'29.9.3'}}
                report[side]['Version'] = version
                with self.subTest(side=side,version=version), self.assertRaises(RuntimeError):
                    validate_versions(report)
        with self.assertRaises(RuntimeError):
            validate_versions({})
