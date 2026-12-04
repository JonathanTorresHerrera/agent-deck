#!/usr/bin/env python3
"""Self-test for leak_check.py; CI runs it next to the check.

Fixtures that must be detected are assembled at run time from pieces, for
example "/home/" + "alice2", because the check scans this file too whenever
it is added or changed, so no line here may hold a literal hit. Internal
names are tested with synthetic tokens and a test-only hash list; the real
hash list is only checked for its shape.
"""

from __future__ import annotations

import io
import json
import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import leak_check as lc  # noqa: E402

SYNTHETIC_NAMES = (
    "zq-fixture-seat",
    "fixture-host-q7",
    "corp-fixture.test",
    "qx_fixture_dir",
    "zqfix9",
    "l0.l1.l2.l3.l4.l5.l6.l7.l8.l9",  # more labels than a checked run
)
TEST_HASHES = frozenset(lc.token_hash(name) for name in SYNTHETIC_NAMES)


def ip(*octets: int) -> str:
    """Build a dotted IPv4 address from its octets."""
    return ".".join(str(octet) for octet in octets)


def email(local: str, domain: str) -> str:
    """Build an e-mail address from its two parts."""
    return local + "@" + domain


def win(drive: str, name: str, sep: str = "\\") -> str:
    """Build a Windows profile path for name."""
    return drive + ":" + sep + "Users" + sep + name


def categories(text: str, hashes: frozenset = TEST_HASHES) -> set:
    """Return the set of categories the scanner finds in text."""
    return {category for category, _, _ in lc.scan_text(text, hashes)}


MUST_HIT = {
    lc.CAT_PATH: [
        win("C", "alice2") + "\\Documents",
        win("c", "alice2", "/") + "/x",
        win("D", "alice2", "\\\\"),  # escaped, as in source code or JSON
        "/home/" + "alice2" + "/",
        "HOME=/home/" + "alice2",
        "/Users/" + "alice2" + "/Library",
        "/mnt/c/Users/" + "alice2" + "/x",
        "/c/Users/" + "alice2" + "/x",
        "\\\\wsl$\\Ubuntu\\home\\" + "alice2",
        "/home/" + "ab" + "/x",  # two letters are a name, one is a placeholder
    ],
    lc.CAT_IP: [
        ip(192, 168, 1, 7),
        ip(10, 1, 2, 3),
        ip(172, 16, 0, 5),
        ip(172, 31, 255, 255),
        ip(100, 64, 0, 1),
        ip(100, 127, 255, 254),
        "http://" + ip(10, 0, 0, 8) + ":3000/x",
        "ends a sentence " + ip(192, 168, 4, 20) + ".",
        "subnet " + ip(192, 168, 4, 0) + "/22",
    ],
    lc.CAT_EMAIL: [
        email("bob", "corp.test"),
        "<" + email("first.last+tag", "sub.corp.test") + ">",
        "mailto:" + email("ops", "corp.invalid"),
        email("someone", "github.com"),  # only the exact bot address is allowed
    ],
    lc.CAT_NAME: [
        "zq-fixture-seat",
        "ZQ-Fixture-Seat",
        "C:\\data\\zq-fixture-seat\\x",
        "/srv/qx_fixture_dir/x",
        ".zq-fixture-seat.",
        "--zq-fixture-seat",
        "a.b.corp-fixture.test",  # every dot-suffix is checked
        "pre.l0.l1.l2.l3.l4.l5.l6.l7.l8.l9",  # however many labels it has
        "fixture-host-q7.local",  # a host name followed by a domain
        "fixture-host-q7.tail0000.ts.net",
        "ssh u@fixture-host-q7",
        "(ZQFIX9)",
    ],
}

MUST_PASS = [
    # Placeholders, templates and CI runner homes.
    "/home/runner/work/x",
    "C:\\Users\\runneradmin\\x",
    "/Users/runner/x",
    "/home/<name>/",
    "/home/$USER/",
    "/home/${USER}/x",
    "C:\\Users\\%USERNAME%\\x",
    "/Users/{user}/x",
    "/Users/Shared/x",
    "C:\\Users\\Public\\x",
    "C:\\Users\\Default\\x",
    "/home/alice/",
    "/home/linuxbrew/.linuxbrew",
    "/home/ubuntu/x",
    "/home/u/.claude",
    "C:\\Users\\u\\AppData",
    "/mnt/c/Users/u/x",
    "/Users/u/x",
    "/api/users/42/",
    "/var/www/home/page",
    "$HOME/.config",
    # Loopback, documentation, public and malformed addresses; range edges.
    "127.0.0.1",
    "192.0.2.10",
    "198.51.100.7",
    "203.0.113.9",
    "8.8.8.8",
    "1.2.3.4.5",
    "version 10.1.2.3.4",
    "256.1.1.1",
    "172.15.0.1",
    "172.32.0.1",
    "100.63.255.255",
    "100.128.0.1",
    "192.169.0.1",
    # The four whole private ranges, built at run time.
    ip(10, 0, 0, 0) + "/8",
    ip(172, 16, 0, 0) + "/12",
    ip(192, 168, 0, 0) + "/16",
    ip(100, 64, 0, 0) + "/10",
    # Allowed e-mail forms, and look-alikes that are not addresses.
    "Co-Authored-By: Claude <noreply@anthropic.com>",
    "12345+someone@users.noreply.github.com",
    "Signed-off-by: dependabot[bot] <support@github.com>",
    "no-reply@corp.test",
    "alice@example.com",
    "x@mail.example.org",
    "y@example.net",
    "git@github.com:owner/repo.git",
    "go install example.org/tool@v1.2.3",
    "uses: actions/checkout@v7",
    "logo@2x.png",
    "user@localhost",
    # Near misses for the synthetic names.
    "zq-fixture-seats",
    "prefix-zq-fixture-seat",
    "zq_fixture_seat",
    "corp-fixture.testing",
    "fixture-host-q7x.local",
    "zqfix",
]


class DetectorTests(unittest.TestCase):
    """Fixtures that must hit, and must not hit, for every category."""

    def test_must_hit(self):
        """Every must-hit fixture is found in its category."""
        for category, texts in MUST_HIT.items():
            for text in texts:
                with self.subTest(category=category, text=text):
                    self.assertIn(category, categories(text))

    def test_must_pass(self):
        """No must-pass fixture hits, with the test list or the real list."""
        for text in MUST_PASS:
            with self.subTest(text=text):
                self.assertEqual(categories(text), set())
                self.assertEqual(categories(text, lc.HASHES), set())

    def test_shown_paths_are_masked(self):
        """A path printed as a location has its hits masked."""
        self.assertEqual(
            lc._shown_path("docs/zq-fixture-seat/a.md", TEST_HASHES), "docs/***/a.md"
        )
        self.assertEqual(lc._shown_path("docs/x\n.md", TEST_HASHES), "docs/x?.md")

    def test_every_name_in_a_token_is_masked(self):
        """A token with a repeated name, or two names, is masked whole."""
        for path in (
            "docs/zqfix9.zqfix9.txt",
            "docs/zqfix9.fixture-host-q7.txt",
            "docs/ZQFIX9.Zqfix9.md",
            "docs/--zqfix9.zqfix9--/a.md",
        ):
            with self.subTest(path=path):
                shown = lc._shown_path(path, TEST_HASHES)
                self.assertTrue(shown.startswith("docs/***"), shown)
                for name in SYNTHETIC_NAMES:
                    self.assertNotIn(name, shown.lower())

    def test_long_dotted_tokens_stay_bounded(self):
        """A token of many labels gives only short candidates; names still hit."""
        filler = ".".join(["a"] * 20000)
        for case, text in (
            ("name first", "zqfix9." + filler),
            ("name last", filler + ".corp-fixture.test"),
        ):
            with self.subTest(case=case):
                longest = max(len(candidate) for candidate in lc._candidates(text))
                self.assertLessEqual(longest, lc._MAX_CANDIDATE)
                self.assertEqual(categories(text), {lc.CAT_NAME})

    def test_real_hash_list_shape(self):
        """The real list holds SHA-256 hex values and none of the test ones."""
        self.assertTrue(lc.HASHES)
        for value in lc.HASHES:
            self.assertRegex(value, r"\A[0-9a-f]{64}\Z")
        self.assertTrue(lc.HASHES.isdisjoint(TEST_HASHES))


def pr_event(base, head, title="Add a feature", body=None, labels=(), base_ref="main"):
    """Build a minimal pull_request event payload."""
    return {
        "pull_request": {
            "title": title,
            "body": body,
            "labels": [{"name": name} for name in labels],
            "base": {"ref": base_ref, "sha": base},
            "head": {"ref": "feature", "sha": head},
        }
    }


class EndToEndTests(unittest.TestCase):
    """Run the whole check against a temporary git repository."""

    def setUp(self):
        """Create an empty repository with a fixture identity."""
        self._tmp = tempfile.TemporaryDirectory()
        self.repo = os.path.join(self._tmp.name, "repo")
        os.mkdir(self.repo)
        self.git("init", "-q")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.com")

    def tearDown(self):
        """Remove the temporary repository."""
        self._tmp.cleanup()

    def git(self, *args):
        """Run git in the fixture repository and return its output."""
        result = subprocess.run(
            ["git", "-C", self.repo, *args],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            check=True,
        )
        return result.stdout.decode("utf-8").strip()

    def commit(self, files, message):
        """Write files, commit them and return the new commit id."""
        for rel, text in files.items():
            full = os.path.join(self.repo, *rel.split("/"))
            os.makedirs(os.path.dirname(full), exist_ok=True)
            with open(full, "w", encoding="utf-8", newline="\n") as handle:
                handle.write(text)
        self.git("add", "-A")
        self.git("commit", "-q", "-m", message)
        return self.git("rev-parse", "HEAD")

    def check(self, event):
        """Run the check on event; return (status, output, job summary)."""
        event_path = os.path.join(self._tmp.name, "event.json")
        summary_path = os.path.join(self._tmp.name, "summary.md")
        with open(event_path, "w", encoding="utf-8") as handle:
            json.dump(event, handle)
        if os.path.exists(summary_path):
            os.remove(summary_path)
        out = io.StringIO()
        status = lc.main(
            ["--event-path", event_path, "--repo", self.repo],
            hashes=TEST_HASHES,
            out=out,
            summary_path=summary_path,
        )
        summary = ""
        if os.path.exists(summary_path):
            with open(summary_path, encoding="utf-8") as handle:
                summary = handle.read()
        return status, out.getvalue(), summary

    def test_reports_locations_but_never_the_matched_text(self):
        """Each surface is reported by location only, and old lines are skipped."""
        leak_path = "/home/" + "alice2" + "/"
        leak_ip = ip(10, 9, 8, 7)
        leak_email = email("bob", "corp.test")
        base = self.commit(
            {"old.txt": "kept " + leak_path + "\nremoved " + leak_ip + "\n"}, "Base"
        )
        head = self.commit(
            {
                "old.txt": "kept " + leak_path + "\nclean replacement\n",
                "src/new.txt": "one\ntwo\nthree " + leak_ip + "\n",
                "zq-fixture-seat/notes.md": "fine\n",
            },
            "Add files\n\nContact " + leak_email,
        )
        status, out, summary = self.check(
            pr_event(base, head, title="Fix zq-fixture-seat", body="Fine\r\nSee " + leak_path)
        )
        self.assertEqual(status, 1, out)
        for expected in (
            "PR title",
            "PR body, line 2",
            f"commit {head[:10]}, message line 3",
            "src/new.txt:3",
            "file name ***/notes.md",
        ):
            self.assertIn(expected, out)
        self.assertIn("src/new.txt:3", summary)
        self.assertNotIn("old.txt", out)  # existing and removed lines are not scanned
        for secret in (leak_path, "alice2", leak_ip, leak_email, "zq-fixture-seat"):
            self.assertNotIn(secret, out)
            self.assertNotIn(secret, summary)

    def test_odd_file_names(self):
        """Paths with spaces or quotes are parsed from the diff headers."""
        base = self.commit({"a.txt": "a\n"}, "Base")
        head = self.commit(
            {
                "dir with space/new.txt": ip(192, 168, 1, 7) + "\n",
                'quote"d.txt': "ok\n" + ip(10, 1, 1, 1) + "\n",
            },
            "Add odd names",
        )
        status, out, _ = self.check(pr_event(base, head))
        self.assertEqual(status, 1, out)
        self.assertIn("dir with space/new.txt:1", out)
        self.assertIn('quote"d.txt:2', out)

    def test_renamed_file_is_not_rescanned(self):
        """Moving an existing file does not count its lines as added."""
        base = self.commit(
            {"old/name.txt": "line " + email("dev", "corp.test") + "\n" + "filler\n" * 20},
            "Base",
        )
        os.mkdir(os.path.join(self.repo, "new"))  # git mv needs the target folder
        self.git("mv", "old/name.txt", "new/name.txt")
        self.git("commit", "-q", "-m", "Move a file")
        head = self.git("rev-parse", "HEAD")
        status, out, _ = self.check(pr_event(base, head))
        self.assertEqual(status, 0, out)

    def test_uses_the_current_base_tip(self):
        """A stale base SHA in the payload does not pull base commits in."""
        first = self.commit({"a.txt": "a\n"}, "Base")
        tip = self.commit(
            {"upstream.txt": "sync from " + email("dev", "corp.test") + "\n"}, "Upstream sync"
        )
        self.git("checkout", "-q", "-b", "feature", first)
        self.commit({"b.txt": "b\n"}, "Feature")
        self.git("merge", "-q", "--no-edit", tip)
        head = self.git("rev-parse", "HEAD")
        self.git("update-ref", "refs/remotes/origin/main", tip)
        status, out, _ = self.check(pr_event(first, head))
        self.assertEqual(status, 0, out)

    def test_override_label_passes_and_says_so(self):
        """The override label turns a failure into a pass and is named in the log."""
        base = self.commit({"a.txt": "a\n"}, "Base")
        head = self.commit({"b.txt": ip(192, 168, 1, 7) + "\n"}, "Add b")
        status, out, _ = self.check(pr_event(base, head))
        self.assertEqual(status, 1, out)
        status, out, summary = self.check(
            pr_event(base, head, labels=["other", lc.OVERRIDE_LABEL])
        )
        self.assertEqual(status, 0, out)
        self.assertIn("override", out.lower())
        self.assertIn(lc.OVERRIDE_LABEL, out)
        self.assertIn("b.txt:1", out)
        self.assertNotIn(ip(192, 168, 1, 7), out + summary)

    def test_clean_pull_request_passes(self):
        """A pull request with nothing to report passes."""
        base = self.commit({"a.txt": "a\n"}, "Base")
        head = self.commit(
            {"a.txt": "a\nb\n", "docs/c.md": "Loopback is 127.0.0.1.\n"},
            "Clean change\n\nCo-Authored-By: Claude <noreply@anthropic.com>",
        )
        status, out, _ = self.check(pr_event(base, head))
        self.assertEqual(status, 0, out)
        self.assertIn("No findings", out)

    def test_needs_a_pull_request_event(self):
        """Any other event is an error of the check, not a pass."""
        status, out, _ = self.check({"ref": "refs/heads/main"})
        self.assertEqual(status, 2, out)


if __name__ == "__main__":
    unittest.main()
