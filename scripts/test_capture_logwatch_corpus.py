"""Test the image matrix without launching any container or touching a log."""
import sys
import unittest
from unittest.mock import patch

import capture_logwatch_corpus as corpus


class CaptureImages(unittest.TestCase):
    def images(self, *args: str) -> list[tuple[int, str]]:
        with (
            patch.object(sys, "argv", ["capture", *args]),
            patch.object(corpus, "capture") as capture,
            patch.object(corpus, "serve") as serve,
            patch.object(corpus, "run", side_effect=AssertionError("unexpected external command")),
        ):
            self.assertEqual(corpus.main(), 0)
            calls = serve.call_args_list if "--serve" in args else capture.call_args_list
            unused = capture if "--serve" in args else serve
            unused.assert_not_called()
            return [(c.args[0], c.args[1].format(major=c.args[0])) for c in calls]

    def test_defaults_across_the_matrix(self) -> None:
        earlier = [(n, f"pgvector/pgvector:0.8.2-pg{n}") for n in range(14, 19)]
        self.assertEqual(self.images(), earlier + [(19, "pgvector/pgvector:1.0.0-pg19")])

    def test_server_mode_selects_its_own_major(self) -> None:
        for major, version in [(14, "0.8.2"), (18, "0.8.2"), (19, "1.0.0")]:
            with self.subTest(major=major):
                self.assertEqual(self.images("--serve", str(major)),
                                 [(major, f"pgvector/pgvector:{version}-pg{major}")])

    def test_explicit_image_is_preserved(self) -> None:
        for template in ("fixture:pg{major}", "fixture:local"):
            for flag in ("--majors", "--serve"):
                image = template.format(major=19)
                self.assertEqual(self.images(flag, "19", "--image-template", template),
                                 [(19, image)])

    def test_invalid_major_does_not_run_a_capture(self) -> None:
        with self.assertRaisesRegex(ValueError, "invalid literal"):
            self.images("--majors", "bad")
