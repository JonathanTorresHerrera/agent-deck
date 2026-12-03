"""Tests for seat-usage-refresh (standard library only).

Run from this folder:  python3 -m unittest -v test_seat_usage_refresh

The script computes its paths at import time from HOME and JEV_ROUTER_HOME, so
each test points both at a fresh temporary directory and loads it anew.
Fixtures only: no real home, no real credentials.
"""
import contextlib
import importlib.machinery
import importlib.util
import io
import json
import os
import shutil
import tempfile
import unittest
from unittest import mock
from datetime import datetime, timedelta, timezone

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "seat-usage-refresh")

HEALTH_ENTRY = {
    "provider": "claude",
    "enabled": True,
    "signed_in": False,
    "sign_in_note": "claude.ai login ended",
    "sign_in_changed_at": "2026-12-03T04:48:52.000Z",
    "probe": {
        "state": "failing",
        "last_ok_at": "2026-11-28T15:13:59.000Z",
        "last_attempt_at": "2026-12-03T08:15:01.000Z",
        "failing_since": "2026-12-03T05:00:00.000Z",
        "failures": 4,
        "detail": "401",
        "last_logged_at": "2026-12-03T05:00:00.000Z",
    },
    "login": {"at": "2026-11-05T10:00:00.000Z", "source": "login-command", "age_days": 27.9, "warn": False},
    "alert": "signed_out",
    "alert_since": "2026-12-03T05:10:00.000Z",
    "notified": {"alert": "signed_out", "login_warn_for": None},
}


def iso(dt):
    return dt.strftime("%Y-%m-%dT%H:%M:%SZ")


class RefreshTest(unittest.TestCase):
    def setUp(self):
        # Cleanups are registered before the step they undo, so a setUp that
        # fails part way still removes the folder and restores the environment.
        self.tmp = tempfile.mkdtemp(prefix="seat-usage-test-")
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.home = os.path.join(self.tmp, "home")
        self.router = os.path.join(self.tmp, "router")
        self.router_win = os.path.join(self.tmp, "router-win")
        for d in (self.home, self.router, self.router_win):
            os.makedirs(d)
        saved = {k: os.environ.get(k) for k in ("HOME", "JEV_ROUTER_HOME", "CODEX_HOME")}

        def restore_env():
            for k, v in saved.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v

        self.addCleanup(restore_env)
        os.environ["HOME"] = self.home
        os.environ["JEV_ROUTER_HOME"] = self.router
        os.environ.pop("CODEX_HOME", None)
        loader = importlib.machinery.SourceFileLoader("seat_usage_refresh_under_test", SCRIPT)
        spec = importlib.util.spec_from_loader(loader.name, loader)
        self.mod = importlib.util.module_from_spec(spec)
        loader.exec_module(self.mod)
        self.mod.ROUTER_WIN = self.router_win
        self.out = os.path.join(self.home, ".agent-deck", "seat-usage")
        self.assertEqual(self.mod.OUT, self.out)
        self.assertEqual(self.mod.ROUTER, self.router)

    # -- fixtures ----------------------------------------------------------

    def seat_home(self, name, provider="claude", email="a@example.com"):
        home = os.path.join(self.tmp, "seats", name)
        os.makedirs(home, exist_ok=True)
        if provider == "claude":
            with open(os.path.join(home, ".claude.json"), "w") as f:
                json.dump({"oauthAccount": {"emailAddress": email, "planDisplayName": "Max"}}, f)
        return home

    def registry(self, slots):
        with open(os.path.join(self.router, "accounts.json"), "w") as f:
            json.dump({"slots": slots}, f)

    def health_file(self, seats, generated_at="2026-12-03T08:15:02.123Z", raw=None):
        path = os.path.join(self.router, "seat-health.json")
        with open(path, "w") as f:
            if raw is not None:
                f.write(raw)
            else:
                json.dump({"version": 1, "generated_at": generated_at, "seats": seats}, f)

    def run_main(self, *argv):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf), contextlib.redirect_stderr(io.StringIO()):
            rc = self.mod.main(list(argv))
        self.assertEqual(rc, 0)
        return buf.getvalue()

    def rec(self, name):
        with open(os.path.join(self.out, name + ".json")) as f:
            return json.load(f)

    def two_seats(self):
        self.registry([
            {"id": "claude-2", "provider": "claude", "home": self.seat_home("claude-2")},
            {"id": "claude-5", "provider": "claude", "home": self.seat_home("claude-5")},
        ])

    # -- health ------------------------------------------------------------

    def test_no_health_file_no_health_key(self):
        self.two_seats()
        self.run_main()
        for name in ("claude-2", "claude-5", "codex"):
            rec = self.rec(name)
            self.assertNotIn("health", rec, name)
        self.assertEqual(
            set(self.rec("claude-2")),
            {"seat", "provider", "email", "plan", "windows", "usage_observed_at", "checked_at"},
        )

    def test_health_copied_without_internal_fields(self):
        self.two_seats()
        self.health_file({"claude-2": HEALTH_ENTRY})
        self.run_main()
        h = self.rec("claude-2")["health"]
        want = json.loads(json.dumps(HEALTH_ENTRY))
        del want["notified"]
        del want["probe"]["last_logged_at"]
        want["generated_at"] = "2026-12-03T08:15:02.123Z"
        self.assertEqual(h, want)
        self.assertNotIn("health", self.rec("claude-5"), "a seat absent from the file gets no health")
        # The source file is read, never rewritten.
        with open(os.path.join(self.router, "seat-health.json")) as f:
            self.assertIn("notified", json.load(f)["seats"]["claude-2"])

    def test_login_end_passes_through_untouched(self):
        # Contract 5.B/5.D: login.ends_at and login.days_left reach the seat
        # file exactly as Jev wrote them, null or not.
        self.two_seats()
        ahead = dict(HEALTH_ENTRY, login=dict(HEALTH_ENTRY["login"], ends_at="2026-12-05T21:05:00.000Z",
                                              days_left=2.5, warn=True))
        unknown = dict(HEALTH_ENTRY, login=dict(HEALTH_ENTRY["login"], ends_at=None, days_left=None))
        self.health_file({"claude-2": ahead, "claude-5": unknown})
        self.run_main()
        self.assertEqual(self.rec("claude-2")["health"]["login"], ahead["login"])
        self.assertEqual(self.rec("claude-5")["health"]["login"], unknown["login"])
        self.assertIsNone(self.rec("claude-5")["health"]["login"]["ends_at"])

    def test_only_listed_keys_are_copied(self):
        # Contract 6.I: a key Jev adds later does not flow into the seat files.
        self.two_seats()
        self.health_file({"claude-2": dict(HEALTH_ENTRY, future_key={"x": 1}, post_failure=None)})
        self.run_main()
        h = self.rec("claude-2")["health"]
        self.assertNotIn("future_key", h)
        self.assertNotIn("post_failure", h)
        self.assertEqual(set(h), {"provider", "enabled", "signed_in", "sign_in_note", "sign_in_changed_at",
                                  "probe", "login", "alert", "alert_since", "generated_at"})

    def test_evaluated_at_is_the_seats_generated_at(self):
        # Contract 6.I: each seat is judged by the run that computed it.
        self.two_seats()
        self.health_file({"claude-2": dict(HEALTH_ENTRY, evaluated_at="2026-12-03T07:00:00.000Z"),
                          "claude-5": HEALTH_ENTRY})
        self.run_main()
        h2 = self.rec("claude-2")["health"]
        self.assertEqual(h2["generated_at"], "2026-12-03T07:00:00.000Z")
        self.assertEqual(h2["evaluated_at"], "2026-12-03T07:00:00.000Z")
        h5 = self.rec("claude-5")["health"]
        self.assertEqual(h5["generated_at"], "2026-12-03T08:15:02.123Z")
        self.assertNotIn("evaluated_at", h5)

    # -- runs side by side (contract 6.N) ----------------------------------

    def test_temp_name_is_unique_to_the_process(self):
        self.two_seats()
        os.makedirs(os.path.join(self.out, "claude-2.json.tmp"))  # another run's fixed temp name
        self.run_main()
        self.assertEqual(self.rec("claude-2")["seat"], "claude-2")

    def test_failed_rename_leaves_no_temp_file(self):
        self.two_seats()
        os.makedirs(self.out, exist_ok=True)
        with mock.patch.object(self.mod.os, "replace", side_effect=OSError("busy")):
            self.run_main("--seat", "claude-2")
        self.assertEqual([f for f in os.listdir(self.out) if f.endswith(".tmp")], [])

    def test_file_that_vanishes_is_skipped(self):
        self.two_seats()
        self.stale("gone", 0, checked=False)
        self.stale("claude-old", 8)
        real = os.path.getmtime

        def getmtime(p):
            if os.path.basename(p) == "gone.json":
                raise FileNotFoundError(p)
            return real(p)

        with mock.patch.object(self.mod.os.path, "getmtime", side_effect=getmtime):
            self.run_main()
        self.assertEqual(len(self.archived()), 1)
        self.assertTrue(self.archived()[0].startswith("claude-old."))

    def test_archive_folder_that_cannot_be_made(self):
        self.two_seats()
        self.stale("claude-old", 8)
        with open(os.path.join(self.out, "archive"), "w") as f:
            f.write("a file where the folder should be")
        out = self.run_main()
        self.assertIn("3 seat(s)", out)  # claude-2, claude-5 and the codex default
        self.assertTrue(os.path.exists(os.path.join(self.out, "claude-old.json")))
        self.assertEqual(self.rec("claude-2")["seat"], "claude-2")

    def test_health_with_null_parts(self):
        self.two_seats()
        entry = {"provider": "claude", "enabled": True, "signed_in": None, "probe": None,
                 "login": None, "alert": "ok", "alert_since": None}
        self.health_file({"claude-2": entry, "claude-5": None})
        self.run_main()
        h = self.rec("claude-2")["health"]
        self.assertIsNone(h["probe"])
        self.assertIsNone(h["signed_in"])
        self.assertEqual(h["generated_at"], "2026-12-03T08:15:02.123Z")
        self.assertNotIn("health", self.rec("claude-5"), "a null entry is no health")

    def test_unreadable_health_file_is_ignored(self):
        self.two_seats()
        for raw in ("", "{\"seats\": {\"claude-2\": ", "[]", "{\"seats\": []}"):
            self.health_file(None, raw=raw)
            self.run_main()
            self.assertNotIn("health", self.rec("claude-2"), repr(raw))

    def test_alias_records_get_their_owners_health(self):
        claude_default = os.path.join(self.home, ".claude")
        os.makedirs(claude_default)
        with open(os.path.join(claude_default, ".claude.json"), "w") as f:
            json.dump({"oauthAccount": {"emailAddress": "d@example.com"}}, f)
        codex_default = os.path.join(self.home, ".codex")
        os.makedirs(codex_default)
        self.registry([
            {"id": "claude-1", "provider": "claude", "home": claude_default},
            {"id": "codex-3", "provider": "codex", "home": codex_default},
        ])
        codex_entry = dict(HEALTH_ENTRY, provider="codex",
                           login={"at": None, "source": None, "age_days": None, "warn": False})
        self.health_file({"claude-1": HEALTH_ENTRY, "codex-3": codex_entry})
        self.run_main()
        self.assertEqual(self.rec("claude")["default_of"], "claude-1")
        self.assertEqual(self.rec("claude")["health"], self.rec("claude-1")["health"])
        self.assertEqual(self.rec("codex")["health"], self.rec("codex-3")["health"])
        self.assertEqual(self.rec("codex")["health"]["provider"], "codex")

    def test_alias_on_single_seat_run(self):
        claude_default = os.path.join(self.home, ".claude")
        os.makedirs(claude_default)
        self.registry([{"id": "claude-1", "provider": "claude", "home": claude_default}])
        self.health_file({"claude-1": HEALTH_ENTRY})
        self.run_main("--seat", "claude-1")
        self.assertEqual(self.rec("claude")["health"]["alert"], "signed_out")

    # -- the codex alias (contract 8.B) -------------------------------------

    def codex_entry(self, detail):
        return dict(HEALTH_ENTRY, provider="codex", probe=dict(HEALTH_ENTRY["probe"], detail=detail),
                    login={"at": None, "source": None, "age_days": None, "warn": False})

    def codex_default(self):
        d = os.path.join(self.home, ".codex")
        os.makedirs(d, exist_ok=True)
        return d

    def test_codex_alias_written_from_its_owner(self):
        # No registry "codex"; codex-3 owns the default login.
        self.registry([{"id": "codex-3", "provider": "codex", "home": self.codex_default()}])
        self.health_file({"codex-3": self.codex_entry("owner")})
        self.run_main()
        rec = self.rec("codex")
        self.assertEqual(rec["default_of"], "codex-3")
        self.assertEqual(rec["health"]["probe"]["detail"], "owner")
        self.assertEqual(rec["health"], self.rec("codex-3")["health"])

    def test_codex_alias_refreshed_by_its_owners_seat_run(self):
        self.registry([{"id": "codex-3", "provider": "codex", "home": self.codex_default()}])
        self.health_file({"codex-3": self.codex_entry("first")})
        self.run_main()
        self.health_file({"codex-3": self.codex_entry("second")})
        self.run_main("--seat", "codex-3")
        rec = self.rec("codex")
        self.assertEqual(rec["default_of"], "codex-3")
        self.assertEqual(rec["health"]["probe"]["detail"], "second")

    def test_registry_codex_keeps_its_own_record(self):
        other = self.seat_home("codex-3", provider="codex")
        self.registry([
            {"id": "codex", "provider": "codex", "home": self.codex_default()},
            {"id": "codex-3", "provider": "codex", "home": other},
        ])
        self.health_file({"codex": self.codex_entry("own"), "codex-3": self.codex_entry("other")})
        self.run_main()
        rec = self.rec("codex")
        self.assertNotIn("default_of", rec)
        self.assertEqual(rec["health"]["probe"]["detail"], "own")
        path = os.path.join(self.out, "codex.json")
        with open(path, "rb") as f:
            before = f.read()
        t = (datetime.now(timezone.utc) - timedelta(hours=1)).timestamp()
        os.utime(path, (t, t))
        self.health_file({"codex": self.codex_entry("own2"), "codex-3": self.codex_entry("other2")})
        self.run_main("--seat", "codex-3")
        with open(path, "rb") as f:
            self.assertEqual(f.read(), before, "a run for another home leaves codex.json alone")
        self.assertEqual(os.path.getmtime(path), t)

    def test_registry_codex_carries_only_its_own_health(self):
        # A second seat on the same login has health; the seat named codex has none.
        self.registry([
            {"id": "codex", "provider": "codex", "home": self.codex_default()},
            {"id": "codex-4", "provider": "codex", "home": self.codex_default()},
        ])
        self.health_file({"codex-4": self.codex_entry("not mine")})
        self.run_main()
        rec = self.rec("codex")
        self.assertNotIn("health", rec)
        self.assertNotIn("default_of", rec)

    def test_codex_fallback_without_owner_has_no_health(self):
        self.two_seats()
        self.health_file({"claude-2": HEALTH_ENTRY})
        self.run_main()
        rec = self.rec("codex")
        self.assertEqual(rec["seat"], "codex")
        self.assertNotIn("health", rec)
        self.assertNotIn("default_of", rec)

    # -- archive -----------------------------------------------------------

    def stale(self, name, days, checked=True):
        os.makedirs(self.out, exist_ok=True)
        rec = {"seat": name}
        if checked:
            rec["checked_at"] = iso(datetime.now(timezone.utc) - timedelta(days=days))
        path = os.path.join(self.out, name + ".json")
        with open(path, "w") as f:
            json.dump(rec, f)
        return path

    def archived(self):
        d = os.path.join(self.out, "archive")
        return sorted(os.listdir(d)) if os.path.isdir(d) else []

    def test_full_run_archives_old_unwritten_files(self):
        self.two_seats()
        self.stale("claude-old", 8)
        self.stale("claude-recent", 6)
        os.makedirs(os.path.join(self.out, "sub.json"))  # a folder, not a file
        with open(os.path.join(self.out, "notes.txt"), "w") as f:
            f.write("x")
        out = self.run_main()
        self.assertFalse(os.path.exists(os.path.join(self.out, "claude-old.json")))
        moved = self.archived()
        self.assertEqual(len(moved), 1, moved)
        self.assertRegex(moved[0], r"^claude-old\.\d{8}T\d{6}Z\.json$")
        with open(os.path.join(self.out, "archive", moved[0])) as f:
            self.assertEqual(json.load(f)["seat"], "claude-old")
        self.assertEqual(sum("archived" in l for l in out.splitlines()), 1, out)
        self.assertIn("claude-old.json", out)
        for keep in ("claude-recent.json", "claude-2.json", "claude-5.json", "codex.json", "notes.txt"):
            self.assertTrue(os.path.exists(os.path.join(self.out, keep)), keep)

    def test_seat_written_this_run_is_never_archived(self):
        self.two_seats()
        self.stale("claude-2", 30)  # overwritten by this run, so fresh
        self.run_main()
        self.assertEqual(self.archived(), [])
        self.assertTrue(os.path.exists(os.path.join(self.out, "claude-2.json")))

    def test_registry_that_failed_to_load_sweeps_nothing_recent(self):
        # No registry: only the codex fallback is written. Seats refreshed an
        # hour ago must stay.
        self.stale("claude-2", 1 / 24)
        self.stale("claude-5", 3)
        self.run_main()
        self.assertEqual(self.archived(), [])

    def test_single_seat_run_archives_nothing(self):
        self.two_seats()
        self.stale("claude-old", 30)
        self.run_main("--seat", "claude-2")
        self.assertEqual(self.archived(), [])
        self.assertTrue(os.path.exists(os.path.join(self.out, "claude-old.json")))

    def test_file_without_checked_at_falls_back_to_mtime(self):
        self.two_seats()
        old = self.stale("broken-old", 0, checked=False)
        with open(old, "w") as f:
            f.write("{not json")
        t = (datetime.now(timezone.utc) - timedelta(days=9)).timestamp()
        os.utime(old, (t, t))
        self.stale("broken-new", 0, checked=False)
        self.run_main()
        self.assertEqual(len(self.archived()), 1)
        self.assertTrue(self.archived()[0].startswith("broken-old."))
        self.assertTrue(os.path.exists(os.path.join(self.out, "broken-new.json")))


if __name__ == "__main__":
    unittest.main()
