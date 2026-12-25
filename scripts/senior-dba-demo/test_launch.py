"""Unit tests use synthetic values only. No Docker daemon or clipboard is accessed."""
import contextlib
import io
import json
import re
import secrets
import subprocess
import sys
import unittest
from unittest.mock import Mock, call, patch

import launch
from verify import DemoError

TAG = "b" * 20
ITEM = "c" * 64
NET = "d" * 64
OTHER = "a" * 64
RC = "pg-sage-local:2.7.0-rc.8.00ff06648"
RC_REVISION = "00ff066489a7263f9861fa1c8e57e1670b613818"
OLD_REVISION = "7b84c367d59ec129c2c82982c90ca0b38a8bb814"


def labels(version, revision):
    return json.dumps({"org.opencontainers.image.version": version,
                       "org.opencontainers.image.revision": revision})


class Scope(unittest.TestCase):
    def test_app_tag_matches_version(self):
        version = (launch.HERE.parents[1] / "VERSION").read_text(encoding="utf8").strip()
        self.assertEqual(launch.APP, "pg-sage-local:" + version)

    def test_version_and_local_endpoint(self):
        self.assertEqual(launch.PIPE, "npipe:////./pipe/dockerDesktopLinuxEngine")
        self.assertIn("pg_stat_statements,pg_hint_plan", launch.START_PG)
        self.assertIn("pg_stat_statements.max=50000", launch.START_PG)
        self.assertIn("listen_addresses=127.0.0.1", launch.START_PG)

    @patch("launch.run")
    @patch("launch.docker")
    def test_invalid_cleanup_never_starts_or_deletes(self, docker, run):
        for bad in ("", "1", TAG + "a", TAG.upper(), "b" * 19 + "*", TAG + "\n"):
            with patch.object(sys, "argv", ["demo", "--down", bad]):
                with self.assertRaisesRegex(DemoError, "Invalid demo ID"):
                    launch.main()
        docker.assert_not_called()
        run.assert_not_called()

    @patch("launch.docker")
    def test_delete_exact_tag_name_and_immutable_id_only(self, docker):
        def resources(kind, verb, *args):
            if verb == "ls":
                self.assertIn("label=" + launch.tagged(TAG), args)
                self.assertIn("--no-trunc", args)
                return ITEM + "\n" + OTHER if kind == "container" else NET
            if verb == "inspect":
                return {ITEM: "/" + launch.PREFIX + TAG + "-pg", OTHER: "/other",
                        NET: launch.PREFIX + TAG + "-net"}[args[0]]
            self.assertEqual(verb, "rm")
            return args[-1]

        docker.side_effect = resources
        launch.cleanup(TAG)
        removals = [c.args for c in docker.call_args_list if c.args[1] == "rm"]
        self.assertEqual(removals, [("container", "rm", "-f", "-v", ITEM),
                                    ("network", "rm", NET)])

    @patch("launch.docker", return_value="not-a-full-id")
    def test_refuse_untrusted_lookup(self, docker):
        with self.assertRaisesRegex(DemoError, "resource ID"):
            launch.cleanup(TAG)
        self.assertEqual(len(docker.call_args_list), 1)

    @patch("launch.docker")
    def test_ports(self, docker):
        for host, port in [("127.0.0.1", 1), ("127.0.0.1", 65535), ("127.0.0.1", 0),
                           ("127.0.0.1", 65536), ("0.0.0.0", 2001), ("::", 123)]:
            public = {"HostIp": host, "HostPort": str(port)}
            docker.return_value = json.dumps({"5432/tcp": None, "8080/tcp": [public]})
            if host == "127.0.0.1" and port in (1, 65535):
                self.assertEqual(launch.published_port(ITEM), port)
            else:
                self.assertRaises(DemoError, launch.published_port, ITEM)
        for bad in ({}, None, {"8080/tcp": [public, public]},
                    {"8080/tcp": [public], "5432/tcp": [public]}, {"8080/tcp": [""]}):
            docker.return_value = json.dumps(bad)
            self.assertRaises(DemoError, launch.published_port, ITEM)

    @patch("launch.local_images")
    @patch("launch.start_db")
    @patch("launch.cleanup")
    @patch("launch.docker", return_value=ITEM)
    def test_existing_tag_stops_before_launch_and_cleanup(self, _, cleanup, start, images):
        self.assertRaisesRegex(DemoError, "already exists", launch.run, True)
        start.assert_not_called()
        cleanup.assert_not_called()

    @patch("launch.sp.run")
    def test_no_passphrase_in_command_or_diagnostic(self, run):
        private = secrets.token_hex(20)
        run.return_value = subprocess.CompletedProcess([], 1, b"", private.encode())
        with self.assertRaises(DemoError) as raised:
            launch.docker("exec", data=private.encode())
        self.assertNotIn(private, str(raised.exception))
        self.assertNotIn(private, repr(run.call_args.args))
        self.assertEqual(run.call_args.kwargs["input"], private.encode())


class Consent(unittest.TestCase):
    @patch("launch.clipboard")
    def test_operations_require_distinct_interactive_consent(self, clipboard):
        private = secrets.token_hex(20)
        stream = io.StringIO()
        with contextlib.redirect_stdout(stream):
            for choices in (["q"], ["x", "q"], ["c", "q"], ["c", EOFError()]):
                with patch("builtins.input", side_effect=choices):
                    with contextlib.suppress(EOFError):
                        launch.interact(1234, TAG, private)
                expected = [call(TAG, private)] if choices[0] == "c" else []
                self.assertEqual(clipboard.call_args_list, expected)
                clipboard.reset_mock()
            with patch("builtins.input", side_effect=["c", "x", "x", "q"]):
                launch.interact(1234, TAG, private)
        self.assertEqual(clipboard.call_args_list, [call(TAG, private), call(TAG)])
        self.assertNotIn(private, stream.getvalue())

    @patch("launch.clipboard")
    def test_clipboard_busy_requires_a_fresh_instruction(self, clipboard):
        private = secrets.token_hex(20)
        clipboard.side_effect = [DemoError("busy"), None, OSError(), None]
        with patch("builtins.input", side_effect=["c", "x", "c", "x", "x", "q"]):
            launch.interact(1234, TAG, private)
        self.assertEqual(clipboard.call_args_list, [
            call(TAG, private), call(TAG, private), call(TAG), call(TAG),
        ])

    @patch("launch.sp.run")
    def test_interactive_password_only_on_stdin(self, run):
        private = secrets.token_hex(20)
        run.return_value.returncode = 0
        with patch.dict("os.environ", {"SystemRoot": "Windows"}):
            launch.clipboard(TAG, private)
        self.assertNotIn(private, repr(run.call_args.args))
        self.assertEqual(run.call_args.kwargs["input"], private.encode())
        self.assertEqual(run.call_args.args[0][-2:], ["Copy", TAG])

    @patch("launch.sp.run")
    def test_browser_input_stays_private_on_error(self, run):
        private = secrets.token_hex(20)
        run.return_value = subprocess.CompletedProcess([], 1, private.encode(), private.encode())
        with self.assertRaisesRegex(DemoError, "Chromium") as raised:
            launch.browser_check(65535, private)
        self.assertNotIn(private, str(raised.exception))
        self.assertNotIn(private, repr(run.call_args.args))
        self.assertEqual(json.loads(run.call_args.kwargs["input"])["password"], private)
        for name in ("NODE_DEBUG", "NODE_OPTIONS", "DEBUG", "PWDEBUG"):
            self.assertNotIn(name, run.call_args.kwargs["env"])


class Lifecycle(unittest.TestCase):
    @patch("launch.time.sleep")
    def test_rollover_margin_uses_database_time(self, sleep):
        for second, expected in ((0, None), (3119, None), (3120, 481), (3599, 2)):
            launch.wait_for_window(Mock(return_value=str(second)))
            if expected is not None:
                sleep.assert_called_once_with(expected)
            else:
                sleep.assert_not_called()
            sleep.reset_mock()
        for invalid in ("", "-1", "3600"):
            self.assertRaises(DemoError, launch.wait_for_window, Mock(return_value=invalid))

    @patch("launch.cleanup")
    def test_cleanup_retries_busy_daemon_and_reaps_client(self, cleanup):
        cleanup.side_effect = [subprocess.TimeoutExpired("docker", 1), None]
        client = Mock()
        with patch("launch.time.sleep"):
            launch.shutdown(TAG, [client])
        self.assertEqual(cleanup.call_args_list, [call(TAG), call(TAG)])
        client.wait.assert_called_once()

    @patch("launch.cleanup", side_effect=DemoError("busy"))
    def test_permanent_failure_reports_exact_teardown(self, cleanup):
        client = Mock()
        with patch("launch.time.sleep"):
            with self.assertRaisesRegex(DemoError, "--down " + TAG):
                launch.shutdown(TAG, [client])
        self.assertGreaterEqual(cleanup.call_count, 2)
        self.assertLessEqual(cleanup.call_count, 4)
        client.wait.assert_called_once()

    @patch("launch.local_images")
    @patch("launch.docker", return_value="")
    @patch("launch.start_db")
    @patch("launch.start_web")
    @patch("launch.shutdown")
    @patch("launch.interact")
    def test_partial_start_and_interrupt_clean_up(self, prompt, shutdown, web, db, _, images):
        for error in (DemoError("server failed"), KeyboardInterrupt()):
            db.side_effect = error
            with self.assertRaises(type(error)):
                launch.run(True)
            shutdown.assert_called_once()
            shutdown.reset_mock()
        web.assert_not_called()
        prompt.assert_not_called()


class DockerStartup(unittest.TestCase):
    db_settings = "pg_stat_statements,pg_hint_plan|50000|orders|t"
    options = json.dumps({
        "com.docker.network.bridge.enable_ip_masquerade": "false",
        "com.docker.network.bridge.enable_icc": "false",
    })
    ports = json.dumps({"8080/tcp": [{"HostIp": "127.0.0.1", "HostPort": "18534"}]})

    @patch.object(sys, "platform", "win32")
    @patch("launch.shutil.which", return_value="docker")
    @patch("launch.docker")
    def test_local_images_only(self, docker, which):
        docker.side_effect = ["linux", ITEM, ""]
        self.assertRaisesRegex(DemoError, "Missing local image", launch.local_images)
        self.assertEqual(docker.call_args_list[1].args[:3], ("image", "inspect", launch.APP))
        self.assertEqual(docker.call_args_list[2].args[:3], ("image", "inspect", launch.PG))

    @patch("launch.docker")
    @patch("launch.launch")
    def test_container_flags_are_local_and_ephemeral(self, start, docker):
        private = secrets.token_hex(24)
        docker.side_effect = [NET, self.options, ITEM, "accepting connections", self.db_settings,
                              self.ports]
        pg, _, port = launch.start_db(TAG, private, [])
        self.assertEqual((pg, port), (ITEM, 18534))
        args = docker.call_args_list[2].args
        for flag in ("--pull=never", "--log-driver=none", "--tmpfs", NET,
                     "127.0.0.1::8080", launch.PG, launch.tagged(TAG)):
            self.assertIn(flag, args)
        self.assertNotIn(private, repr(docker.call_args_list))
        start.assert_called_once_with(ITEM, [private], [])

    @patch("launch.docker")
    @patch("launch.launch")
    def test_invalid_bridge_and_weak_pg_settings_refused(self, start, docker):
        docker.side_effect = [NET, "{}"]
        self.assertRaisesRegex(DemoError, "bridge", launch.start_db, TAG, "stub", [])
        start.assert_not_called()
        docker.side_effect = [NET, self.options, ITEM, "accepting connections", "wrong"]
        self.assertRaisesRegex(DemoError, "preload", launch.start_db, TAG, "stub", [])

    @patch("launch.request", return_value=(200, None, b""))
    @patch("launch.docker")
    @patch("launch.launch")
    def test_web_rejects_changed_port_or_stored_credentials(self, start, docker, _):
        db, private = secrets.token_hex(24), secrets.token_hex(20)
        docker.side_effect = [OTHER, "", self.ports]
        self.assertRaisesRegex(DemoError, "mapping", launch.start_web,
                               TAG, ITEM, 18535, db, private, [])
        docker.side_effect = [OTHER, "", self.ports, "[]", private]
        self.assertRaisesRegex(DemoError, "credentials", launch.start_web,
                               TAG, ITEM, 18534, db, private, [])
        self.assertIn("container:" + ITEM, docker.call_args_list[0].args)
        self.assertNotIn(private, repr(docker.call_args_list))

    @patch("launch.sp.Popen")
    def test_container_stdin_only(self, popen):
        private = secrets.token_hex(24)
        proc = popen.return_value
        attached = []
        launch.launch(ITEM, [private], attached)
        self.assertEqual(attached, [proc])
        self.assertNotIn(private, repr(popen.call_args))
        proc.stdin.__enter__.return_value.write.assert_called_once_with((private + "\n").encode())

    @patch("launch.cleanup")
    def test_reap_only_stuck_attachment(self, cleanup):
        stuck, exited = Mock(), Mock()
        stuck.wait.side_effect = [subprocess.TimeoutExpired("docker", 1), 0]
        launch.shutdown(TAG, [stuck, exited])
        self.assertEqual(stuck.wait.call_count, 2)
        stuck.kill.assert_called_once()
        exited.kill.assert_not_called()
        cleanup.assert_called_once_with(TAG)

    @patch("launch.local_images")
    @patch("launch.docker", return_value="")
    @patch("launch.start_db")
    @patch("launch.start_web")
    @patch("launch.shutdown")
    @patch("launch.interact")
    @patch("launch.verify_review")
    @patch("launch.browser_check")
    def test_smoke_modes_no_prompt(self, browser, verify, prompt, stop, web, db, _, images):
        for mode in ("--smoke", "--browser-check"):
            query = Mock(side_effect=["100", "", "t"])
            db.return_value = ITEM, query, 18534
            with patch.object(sys, "argv", ["demo", mode]):
                launch.main()
            seed = query.call_args_list[1].args[0]
            self.assertIn("INSERT INTO sage.review_trigger", seed)
            self.assertNotIn("INSERT INTO sage.plan_approval", seed)
            if mode == "--browser-check":
                self.assertIn("sage.execution_attempt", query.call_args_list[2].args[0])
                self.assertIn("sage.review_view", query.call_args_list[2].args[0])
            else:
                browser.assert_not_called()
        prompt.assert_not_called()
        self.assertEqual(stop.call_count, 2)
        self.assertEqual(verify.call_count, 2)
        self.assertEqual(browser.call_count, 1)


class ImageIdentity(unittest.TestCase):
    @patch.object(sys, "platform", "win32")
    @patch("launch.shutil.which", return_value="docker")
    @patch("launch.docker")
    def test_local_images_rejects_wrong_revision(self, docker, which):
        with patch("launch.APP", RC):
            docker.side_effect = ["linux", ITEM, ITEM, labels(RC[14:], RC_REVISION)]
            launch.local_images()
            self.assertEqual(docker.call_args_list[3].args[:3], ("image", "inspect", RC))
            for version, revision in ((RC[14:], OLD_REVISION), ("2.7.0-preview.7", RC_REVISION),
                                      (RC[14:], ""), ("", RC_REVISION)):
                docker.side_effect = ["linux", ITEM, ITEM, labels(version, revision)]
                self.assertRaisesRegex(DemoError, RC, launch.local_images)
            for raw in ("null", "[]", "not json"):
                docker.side_effect = ["linux", ITEM, ITEM, raw]
                self.assertRaisesRegex(DemoError, RC, launch.local_images)

    @patch.object(sys, "platform", "win32")
    @patch("launch.shutil.which", return_value="docker")
    @patch("launch.docker")
    def test_release_tag_refuses_a_retagged_preview(self, docker, which):
        docker.side_effect = ["linux", ITEM, ITEM, labels("2.7.0", RC_REVISION)]
        launch.local_images()
        docker.side_effect = ["linux", ITEM, ITEM, labels("2.7.0-preview.7", OLD_REVISION)]
        self.assertRaisesRegex(DemoError, launch.APP, launch.local_images)

    @patch("launch.clipboard_preflight", create=True)
    @patch("launch.local_images")
    def test_image_option_selects_a_candidate(self, images, preflight):
        seen = []
        images.side_effect = lambda: seen.append(launch.APP)
        with patch("launch.APP", launch.APP):
            with patch.object(sys, "argv", ["demo", "--check", "--image", RC]):
                launch.main()
        self.assertEqual(seen, [RC])
        for bad in ("ubuntu:latest", "pg-sage-local:2.6.2", "pg-sage-local:2.7.0;rm",
                    "pg-sage-local:2.7.0-", "other/pg-sage-local:2.7.0"):
            with patch("launch.APP", launch.APP), contextlib.redirect_stderr(io.StringIO()):
                with patch.object(sys, "argv", ["demo", "--check", "--image", bad]):
                    self.assertRaises(SystemExit, launch.main)
        self.assertEqual(seen, [RC])


class ClipboardPolicy(unittest.TestCase):
    def helper_args(self, run):
        args = run.call_args.args[0]
        self.assertEqual(args[args.index("-ExecutionPolicy") + 1], "Bypass")
        self.assertLess(args.index("-ExecutionPolicy"), args.index("-File"))
        return args

    @patch("launch.local_images")
    @patch("launch.sp.run")
    def test_check_preflights_clipboard_helper(self, run, images):
        run.return_value = subprocess.CompletedProcess([], 0, b"", b"")
        out = io.StringIO()
        with patch.dict("os.environ", {"SystemRoot": "Windows"}), contextlib.redirect_stdout(out):
            with patch.object(sys, "argv", ["demo", "--check"]):
                launch.main()
        args = self.helper_args(run)
        self.assertEqual(args[-2], "Check")
        self.assertRegex(args[-1], "^[0-9a-f]{20}$")
        self.assertEqual(run.call_args.kwargs["input"], b"")
        self.assertIn("clipboard helper", out.getvalue())
        run.return_value = subprocess.CompletedProcess([], 1, b"", b"")
        with patch.dict("os.environ", {"SystemRoot": "Windows"}):
            with patch.object(sys, "argv", ["demo", "--check"]):
                self.assertRaisesRegex(DemoError, "PowerShell execution policy", launch.main)
        run.side_effect = OSError()
        with patch.dict("os.environ", {"SystemRoot": "Windows"}):
            with patch.object(sys, "argv", ["demo", "--check"]):
                self.assertRaisesRegex(DemoError, "PowerShell execution policy", launch.main)

    @patch("launch.sp.run")
    def test_copy_and_clear_use_a_process_only_policy(self, run):
        run.return_value.returncode = 0
        with patch.dict("os.environ", {"SystemRoot": "Windows"}):
            launch.clipboard(TAG, secrets.token_hex(20))
            self.assertEqual(self.helper_args(run)[-2:], ["Copy", TAG])
            launch.clipboard(TAG)
            self.assertEqual(self.helper_args(run)[-2:], ["Clear", TAG])
        self.assertNotIn("Set-ExecutionPolicy", repr(run.call_args_list))

    @patch("launch.local_images")
    @patch("launch.docker", return_value="")
    @patch("launch.start_db")
    @patch("launch.shutdown")
    @patch("launch.sp.run")
    def test_start_refuses_a_blocked_helper_before_startup(self, run, stop, db, _, images):
        run.return_value = subprocess.CompletedProcess([], 1, b"", b"")
        with patch.dict("os.environ", {"SystemRoot": "Windows"}):
            self.assertRaisesRegex(DemoError, "PowerShell execution policy", launch.run, False)
        db.assert_not_called()
        stop.assert_not_called()
        db.side_effect = DemoError("stop here")
        with patch.dict("os.environ", {"SystemRoot": "Windows"}):
            for smoke, browser in ((True, False), (True, True)):
                run.reset_mock()
                self.assertRaisesRegex(DemoError, "stop here", launch.run, smoke, browser)
                run.assert_not_called()


class Walkthrough(unittest.TestCase):
    @patch("launch.local_images")
    @patch("launch.docker", return_value="")
    @patch("launch.start_db", side_effect=DemoError("server failed"))
    @patch("launch.cleanup", side_effect=DemoError("busy"))
    @patch("launch.time.sleep")
    def test_cleanup_hint_uses_absolute_launcher_path(self, sleep, cleanup, db, _, images):
        expected = 'python -B "' + str(launch.HERE / "launch.py") + '" --down '
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            with self.assertRaises(DemoError) as raised:
                launch.run(True)
        self.assertIn(expected + re.search("[0-9a-f]{20}", out.getvalue()).group(0),
                      out.getvalue())
        self.assertIn(expected, str(raised.exception))
        self.assertTrue((launch.HERE / "launch.py").is_absolute())

    @patch("launch.local_images")
    @patch("launch.docker", return_value="")
    @patch("launch.start_db")
    @patch("launch.start_web")
    @patch("launch.wait_for_window")
    @patch("launch.verify_review")
    @patch("launch.interact")
    @patch("launch.shutdown")
    @patch("launch.sp.run")
    def test_start_waits_for_window_before_web(self, run, stop, prompt, verify, window, web,
                                               db, _, images):
        run.return_value = subprocess.CompletedProcess([], 0, b"", b"")
        order = Mock()
        order.attach_mock(window, "window")
        order.attach_mock(web, "web")
        order.attach_mock(prompt, "prompt")
        db.return_value = ITEM, Mock(return_value=""), 18534
        with patch.dict("os.environ", {"SystemRoot": "Windows"}):
            with contextlib.redirect_stdout(io.StringIO()):
                launch.run(False)
                self.assertEqual([c[0] for c in order.mock_calls],
                                 ["window", "web", "window", "prompt"])
                order.reset_mock()
                launch.run(True)
        self.assertEqual([c[0] for c in order.mock_calls], ["web", "window"])

    @patch("launch.clipboard")
    def test_unmarked_clear_and_unknown_input_are_acknowledged(self, clipboard):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            with patch("builtins.input", side_effect=["x", "z", "", "q"]):
                launch.interact(1234, TAG, secrets.token_hex(20))
        clipboard.assert_not_called()
        self.assertEqual(out.getvalue().count("Nothing to clear."), 1)
        self.assertEqual(out.getvalue().count("Enter C, X or Q."), 2)
        clipboard.reset_mock()
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            with patch("builtins.input", side_effect=["c", "x", "x", "q"]):
                launch.interact(1234, TAG, "e" * 40)
        self.assertEqual(clipboard.call_args_list, [call(TAG, "e" * 40), call(TAG)])
        self.assertEqual(out.getvalue().count("Nothing to clear."), 1)
        self.assertNotIn("Enter C, X or Q.", out.getvalue())
