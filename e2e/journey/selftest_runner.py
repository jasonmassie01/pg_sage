"""The runner must use the supplied artifact for the entire evidence run."""
import os
from pathlib import Path
import sys
import stat
import tempfile
import unittest
from unittest.mock import patch

import kit
import runner


class RunnerTests(unittest.TestCase):
    def test_artifact_resolution(self):
        with tempfile.TemporaryDirectory() as tmp:
            package = Path(tmp) / 'pg_sage.exe'
            package.write_bytes(b'test')
            package.chmod(package.stat().st_mode | stat.S_IXUSR)
            with patch.dict(os.environ, {'PATH': tmp}):
                self.assertEqual(runner.resolve_binary('pg_sage.exe'), str(package.resolve()))
            with self.assertRaises(SystemExit):
                runner.resolve_binary(str(Path(tmp) / 'missing'))
            self.assertEqual(runner.resolve_binary(sys.executable), str(Path(sys.executable).resolve()))

    def test_an_open_listener_is_not_a_successful_restart(self):
        with patch('kit.HTTPConnection') as connect:
            connection = connect.return_value
            for status in [503, 404, 200]:
                connection.getresponse.return_value.status = status
                self.assertEqual(kit.api_ready(18080), status == 200)
                connection.request.assert_called_with('HEAD', '/ready')
            for failed in [TimeoutError(), ConnectionRefusedError()]:
                connection.request.side_effect = failed
                self.assertFalse(kit.api_ready(18080))
            self.assertEqual(connection.close.call_count, 5)

    def test_startup_diagnostic_keeps_process_and_database_errors_private(self):
        for line, want in [
            ('bootstrap schema for fake_site: permission denied (SQLSTATE 42501)',
             'schema setup, SQLSTATE 42501'),
            ('admin bootstrap: bad password fake_secret', 'admin bootstrap'),
            ('cannot reach PostgreSQL. Retrying in ten seconds.', 'database connection'),
            ('INITIAL ADMIN PASSWORD: fake_secret', 'generated admin'),
            ('free text fake_secret', 'before sign-in'),
        ]:
            self.assertEqual(kit.startup_stage(line), want)

    def test_rounds(self):
        self.assertEqual(runner.rounds({}), '1')
        self.assertEqual(runner.rounds({'JOURNEY_RUNS': '2'}), '2')
        for invalid in ['', '0', '-1', 'once', '2.2']:
            with self.assertRaises(SystemExit):
                runner.rounds({'JOURNEY_RUNS': invalid})
