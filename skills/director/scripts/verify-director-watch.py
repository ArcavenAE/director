#!/usr/bin/env python3
"""Tests for director-watch. Stub roster command, stub push server on loopback,
a pinned clock. Nothing here reaches a real bus or push service."""

import http.server
import json
import os
import socket
import ssl
import stat
import subprocess
import sys
import tempfile
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
WATCH = os.path.join(HERE, "director-watch")
MIN = 60
T0 = 1_800_000_000  # any fixed instant

STUB = """#!/bin/sh
cat "$STUB_DIR/out"
cat "$STUB_DIR/err" >&2
exit "$(cat "$STUB_DIR/rc")"
"""


class PushHandler(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0))).decode()
        if self.server.mode == "redirect":
            self.send_response(302)
            self.send_header("Location", "/elsewhere")
        elif self.server.mode == "garbled":
            self.wfile.write(("bogus " + self.path + "\r\n\r\n").encode())
            self.close_connection = True
            return
        elif self.server.fail:
            self.send_response(500)
        else:
            self.server.got.append((self.path, body))
            self.send_response(200)
        self.end_headers()

    def do_GET(self):
        self.send_response(200)
        self.end_headers()

    def log_message(self, *args):
        pass


class WatchCase(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = tmp.name
        self.srv = http.server.HTTPServer(("127.0.0.1", 0), PushHandler)
        self.srv.got, self.srv.fail, self.srv.mode = [], False, ""
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.addCleanup(self.srv.server_close)
        self.addCleanup(self.srv.shutdown)
        stub = os.path.join(self.dir, "roster")
        with open(stub, "w") as fh:
            fh.write(STUB)
        os.chmod(stub, 0o755)
        self.env = {
            "PATH": os.environ["PATH"],
            "HOME": self.dir,
            "TZ": "UTC",
            "STUB_DIR": self.dir,
            "DIRECTOR_WATCH_ROSTER": stub,
            "DIRECTOR_WATCH_STATE": os.path.join(self.dir, "state"),
            "DIRECTOR_WATCH_SERVER": "http://127.0.0.1:%d" % self.srv.server_port,
            "DIRECTOR_WATCH_TOPIC_FILE": os.path.join(self.dir, "topic"),
            "DIRECTOR_WATCH_BUS_HOST": "hubhost",
            "DIRECTOR_WATCH_INTERVAL": "300",
        }
        self.run_watch(T0, "topic-init")
        self.now = T0

    def run_watch(self, now, *args):
        env = dict(self.env, DIRECTOR_WATCH_NOW=str(now))
        return subprocess.run([sys.executable, WATCH, *args], env=env,
                              capture_output=True, text=True, timeout=60)

    def bus(self, *cues, rc=0, err="", fresh=True, expiry=None):
        """Set what the stub roster says: one director row per cue."""
        rows = [{"principal": "director", "instance": str(i), "cue": c, "fresh": fresh}
                for i, c in enumerate(cues)]
        if expiry:
            for row in rows:
                row["login_expires_at"] = expiry
        out = json.dumps({"schema_version": 1, "rows": rows}) if rc == 0 else ""
        for name, text in (("out", out), ("err", err), ("rc", str(rc))):
            with open(os.path.join(self.dir, name), "w") as fh:
                fh.write(text)

    def tick(self, minutes=5):
        self.now += minutes * MIN
        return self.run_watch(self.now, "run")

    def ticks(self, n, minutes=5):
        for _ in range(n):
            self.tick(minutes)

    def pushed(self):
        return [body for _, body in self.srv.got]

    def readings(self):
        path = os.path.join(self.env["DIRECTOR_WATCH_STATE"], "readings.jsonl")
        if not os.path.exists(path):
            return []
        with open(path) as fh:
            return [json.loads(line) for line in fh]

    # T0 is 2027-01-15T08:00:00Z
    def test_login_warning_is_sent_once_three_days_before_expiry(self):
        self.bus("live", expiry="2027-01-19T08:00:00Z")
        self.ticks(3)
        self.assertEqual(self.pushed(), [], "warned more than three days ahead")
        self.bus("live", expiry="2027-01-17T08:00:00Z")
        self.ticks(3)
        self.assertEqual(self.pushed(), ["director's login expires at 2027-01-17 08:00 UTC"])
        self.bus("live", expiry="2027-01-18T08:00:00Z")
        self.ticks(3)
        self.assertEqual(len(self.pushed()), 2, "a renewed login inside three days is warned again")

    def test_last_seen_expiry_is_kept_when_the_row_goes(self):
        self.bus("live", expiry="2027-01-18T09:00:00Z")
        self.tick()
        self.bus()
        self.now = T0 + 24 * 60 * MIN
        self.tick()
        self.assertIn("director's login expires at 2027-01-18 09:00 UTC", self.pushed())

    def test_missing_expiry_reads_unknown_and_not_fine(self):
        self.bus("live")
        self.tick()
        got = self.readings()
        self.assertTrue(got, "no reading recorded")
        self.assertEqual(got[-1].get("login_expiry"), "unknown")

    def test_login_check_prints_only_the_time(self):
        claude = os.path.join(self.dir, "claude")
        with open(claude, "w") as fh:
            fh.write("#!/bin/sh\necho '{\"loginExpiresAt\": \"2027-02-01T00:00:00Z\", "
                     "\"loggedIn\": true, \"email\": \"a@example.com\"}'\n")
        os.chmod(claude, 0o755)
        env = dict(self.env, LOGIN_EXPIRY_CLAUDE=claude,
                   LOGIN_EXPIRY_STATE=os.path.join(self.dir, "le"))
        r = subprocess.run([sys.executable, os.path.join(HERE, "login-expiry"), "--expiry"],
                           env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual((r.returncode, r.stdout), (0, "2027-02-01T00:00:00Z\n"),
                         "login-expiry --expiry must print the time alone and exit 0")
        with open(claude, "w") as fh:
            fh.write("#!/bin/sh\necho not-json a@example.com\n")
        r = subprocess.run([sys.executable, os.path.join(HERE, "login-expiry"), "--expiry"],
                           env=env, capture_output=True, text=True, timeout=60)
        self.assertNotEqual(r.returncode, 0, "a failed read must say so by exit status")
        self.assertEqual(r.stdout, "")
        self.assertNotIn("@", r.stderr)

    def pushes_about(self, words):
        return [p for p in self.pushed() if words in p]

    def test_unknown_pauses_the_stall_count(self):
        self.bus("stalled")
        self.ticks(5)  # 20 minutes
        self.bus("unverified")
        self.ticks(3)
        self.bus("stalled")
        self.ticks(3)
        self.assertEqual(len(self.pushes_about("has not read its mail")), 1,
                         "unknown readings must pause the count, not clear it: %r" % self.pushed())

    UNWELL = r"^the phone alert has not seen director working since "

    def cycle(self, pattern, ticks):
        kinds = {"stalled": (("stalled",), {}), "unknown": (("unverified",), {}), "absent": ((), {}),
                 "unreachable": ((), {"rc": 1, "err": "timeout"}), "live": (("live",), {}),
                 "broker": ((), {"rc": 3}), "reader": ((), {"rc": 2}),
                 "refused": ((), {"rc": 1, "err": "authorization violation"})}
        for i in range(ticks):
            cues, kw = kinds[pattern[i % len(pattern)]]
            self.bus(*cues, **kw)
            self.tick()

    def assert_one_unwell_push(self, pattern, ticks=36):
        self.cycle(pattern, ticks)
        self.assertEqual(len(self.pushed()), 1, "mixed bad readings must give one push: %r" % self.pushed())
        self.assertRegex(self.pushed()[0], self.UNWELL)

    def test_no_healthy_reading_stalled_and_unknown_in_turn(self):
        self.assert_one_unwell_push(["stalled", "unknown"])

    def test_no_healthy_reading_stalled_or_unknown_and_unreachable_in_turn(self):
        self.assert_one_unwell_push(["stalled", "unreachable", "unknown", "unreachable"])

    def test_no_healthy_reading_unknown_unknown_stalled(self):
        self.assert_one_unwell_push(["unknown", "unknown", "stalled"])

    def test_no_healthy_reading_reader_faults_alone_after_sixty_minutes(self):
        faults = ["broker", "reader", "refused"]
        self.cycle(faults, 12)  # 55 observed minutes
        self.assertEqual(self.pushed(), [], "pushed before 60 observed minutes")
        self.cycle(faults, 6)
        self.assertEqual(len(self.pushed()), 1, "no push after an hour of reader faults: %r" % self.pushed())
        self.assertRegex(self.pushed()[0], self.UNWELL)
        self.cycle(["live"], 3)
        self.assertEqual(len(self.pushed()), 2, self.pushed())
        self.assertIn("director is working again at ", self.pushed()[1])

    def test_a_healthy_reading_clears_the_unpushed_no_healthy_count(self):
        for _ in range(3):
            self.cycle(["unknown"], 9)
            self.cycle(["live"], 1)
        self.assertEqual(self.pushed(), [])
        self.assertTrue(self.readings())
        self.cycle(["unknown"], 14)
        self.assertEqual(len(self.pushed()), 1, "no push after an unbroken hour: %r" % self.pushed())

    def test_a_plain_two_hour_stall_gives_one_push_and_one_recovery(self):
        self.cycle(["stalled"], 24)
        self.cycle(["live"], 4)
        self.assertEqual(len(self.pushed()), 2, self.pushed())
        self.assertIn("has not read its mail", self.pushed()[0])
        self.assertIn("reading its mail again", self.pushed()[1])

    def test_the_more_exact_sentence_follows_and_recovery_is_sent_once(self):
        self.cycle(["stalled", "unknown"], 15)
        self.cycle(["stalled"], 9)
        self.assertEqual(len(self.pushed()), 2,
                         "the unread-mail sentence did not follow the not-working one: %r" % self.pushed())
        self.assertRegex(self.pushed()[0], self.UNWELL)
        self.assertIn("has not read its mail", self.pushed()[1])
        self.cycle(["live"], 4)
        self.assertEqual(len(self.pushed()), 3, "one recovery sentence, not two: %r" % self.pushed())
        self.assertIn("reading its mail again", self.pushed()[2])

    def test_hub_back_while_director_is_still_not_working(self):
        self.cycle(["unknown"], 14)
        self.cycle(["unreachable"], 6)
        self.cycle(["unknown"], 4)
        self.assertEqual(len(self.pushed()), 3,
                         "the hub coming back was not said while director was still not working: %r" % self.pushed())
        self.assertIn("reachable again", self.pushed()[2])
        self.cycle(["live"], 4)
        self.assertEqual(len(self.pushed()), 4, self.pushed())
        self.assertIn("director is working again", self.pushed()[3])

    def test_a_two_hour_hub_outage_then_healthy_gives_two_messages(self):
        self.cycle(["unreachable"], 24)
        self.cycle(["live"], 6)
        self.assertEqual(len(self.pushed()), 2, self.pushed())
        self.assertIn("has been unreachable", self.pushed()[0])
        self.assertIn("reachable again", self.pushed()[1])

    def test_still_not_working_after_the_hub_returns_is_then_said(self):
        self.cycle(["unreachable"], 24)
        self.cycle(["unknown"], 4)
        self.assertEqual(len(self.pushed()), 3,
                         "director still not working after the hub returned was not said: %r" % self.pushed())
        self.assertRegex(self.pushed()[2], self.UNWELL)

    def test_a_waiting_login_warning_is_dropped_for_a_new_expiry(self):
        self.srv.fail = True
        self.bus("live", expiry="2027-01-17T08:00:00Z")
        self.tick()
        self.bus("live", expiry="2027-03-01T08:00:00Z")
        self.tick()
        self.srv.fail = False
        self.tick()
        self.assertEqual(self.pushed(), [], "a warning for a replaced login was still sent")

    def queue_a_warning_then_drop_the_expiry(self):
        self.srv.fail = True
        self.bus("live", expiry="2027-01-17T08:00:00Z")
        self.tick()
        self.bus("live")  # the rows stop carrying the expiry for more than three hours
        self.ticks(40)
        self.srv.fail = False
        self.tick()

    def test_a_waiting_login_warning_is_dropped_with_its_expiry(self):
        self.queue_a_warning_then_drop_the_expiry()
        self.assertEqual(self.pushed(), [], "a warning for a dropped expiry was still sent")

    def test_an_unsent_warning_is_sent_once_when_the_dropped_expiry_returns(self):
        self.queue_a_warning_then_drop_the_expiry()
        self.assertEqual(self.pushed(), [], "a warning for a dropped expiry was still sent")
        self.bus("live", expiry="2027-01-17T08:00:00Z")
        self.ticks(3)
        self.assertEqual(self.pushed(), ["director's login expires at 2027-01-17 08:00 UTC"],
                         "an expiry that came back was not warned once")

    def test_a_sent_warning_is_not_repeated_when_the_dropped_expiry_returns(self):
        self.bus("live", expiry="2027-01-17T08:00:00Z")
        self.tick()
        self.bus("live")
        self.ticks(40)
        self.bus("live", expiry="2027-01-17T08:00:00Z")
        self.ticks(3)
        self.assertEqual(self.pushed(), ["director's login expires at 2027-01-17 08:00 UTC"],
                         "a warning already sent was sent again")

    def test_a_day_of_live_readings_pushes_nothing(self):
        self.env["DIRECTOR_WATCH_INTERVAL"] = "1800"
        self.bus("live")
        self.ticks(48, minutes=30)
        self.assertEqual(self.pushed(), [], "an idle day with director live raised an alert")
        self.assertEqual([r["observation"] for r in self.readings()], ["healthy"] * 48,
                         "the day was not read as 48 healthy readings")

    def test_a_stall_from_minute_sixty_pushes_at_minute_ninety_and_not_before(self):
        self.bus("live")
        self.ticks(11)  # minutes 5 to 55
        self.bus("stalled")
        self.ticks(6)  # minutes 60 to 85
        self.assertEqual(self.pushed(), [], "pushed before 30 minutes of stalled readings")
        self.tick()  # minute 90
        self.assertEqual(len(self.pushed()), 1, "no push at minute 90: %r" % self.pushed())
        self.assertIn("has not read its mail", self.pushed()[0])

    def block_the_log(self):
        path = os.path.join(self.env["DIRECTOR_WATCH_STATE"], "readings.jsonl")
        os.makedirs(path)

    def test_a_failed_log_write_does_not_stop_a_run(self):
        self.block_the_log()
        self.bus("stalled")
        out = ""
        for _ in range(8):
            r = self.tick()
            out += r.stdout + r.stderr
        self.assertEqual(len(self.pushed()), 1, "a failed log write stopped the alert: " + out[-200:])
        self.assertNotIn("Traceback", out, "a failed log write ended in a traceback")

    def test_a_failed_log_write_does_not_stop_a_run_with_a_failed_push(self):
        self.block_the_log()
        self.srv.mode = "garbled"
        self.bus("stalled")
        out, r = "", None
        for _ in range(8):
            r = self.tick()
            out += r.stdout + r.stderr
        self.assertNotIn("Traceback", out, "a failed log write ended in a traceback")
        self.assertIn("push failed", r.stderr, "the failed push must still be said")
        self.assertEqual(r.returncode, 1)
        with open(self.env["DIRECTOR_WATCH_TOPIC_FILE"]) as fh:
            self.assertNotIn(fh.read().strip(), out, "private value in output")

    def test_a_short_good_spell_changes_nothing(self):
        self.bus(rc=1, err="timeout")
        self.ticks(5)
        for _ in range(3):
            self.bus("live")
            self.tick(minutes=1)
            self.bus(rc=1, err="timeout")
            self.ticks(2)
        self.assertEqual(len(self.pushed()), 1, "short good spells must not end the event: %r" % self.pushed())
        self.bus("live")
        self.ticks(2)
        self.assertEqual(len(self.pushed()), 1, "recovered before 10 observed good minutes")
        self.ticks(1)
        self.assertEqual(len(self.pushed()), 2, "no recovery after 10 good minutes: %r" % self.pushed())

    def test_a_good_reading_clears_a_stall_that_was_not_pushed(self):
        for _ in range(3):
            self.bus("stalled")
            self.ticks(5)  # 20 minutes
            self.bus("live")
            self.tick()
        self.assertEqual(self.pushed(), [], "separate short stalls were added into one outage")
        self.bus("stalled")
        self.tick()
        began = self.now
        self.ticks(6)
        import datetime
        since = datetime.datetime.fromtimestamp(began, datetime.timezone.utc).strftime("%Y-%m-%d %H:%M UTC")
        self.assertEqual(self.pushed(), ["director has not read its mail since " + since])

    def test_expiry_is_dropped_after_three_hours_of_rows_without_it(self):
        self.bus("live", expiry="2027-01-19T08:00:00Z")  # four days ahead
        self.tick()
        self.bus("live")  # the login was renewed and the new time could not be read
        self.ticks(40)
        self.now = T0 + 2 * 24 * 60 * MIN
        self.tick()
        self.assertEqual(self.pushes_about("login expires"), [], "an old expiry was reported")

    def test_expiry_is_kept_when_the_field_is_missing_only_briefly(self):
        self.bus("live", expiry="2027-01-19T08:00:00Z")
        self.tick()
        self.bus("live")
        self.ticks(30)
        self.now = T0 + 2 * 24 * 60 * MIN
        self.tick()
        self.assertEqual(len(self.pushes_about("login expires")), 1, "a two and a half hour blank dropped it")

    def test_a_date_that_does_not_exist_is_skipped(self):
        self.bus("stalled", expiry="2027-02-30T00:00:00Z")
        r = None
        for _ in range(8):
            r = self.tick()
        self.assertEqual(r.returncode, 0, "a bad date stopped the run: " + r.stderr[-200:])
        self.assertEqual(len(self.pushes_about("has not read its mail")), 1, "alerts stopped: %r" % self.pushed())

    def test_a_second_run_at_once_fails_and_says_so(self):
        self.bus("live")
        self.tick()
        import fcntl
        with open(os.path.join(self.env["DIRECTOR_WATCH_STATE"], "lock"), "a") as held:
            fcntl.flock(held, fcntl.LOCK_EX)
            r = self.tick()
        self.assertEqual(r.returncode, 1, "a run that tested nothing must not succeed: " + r.stderr[-200:])
        self.assertEqual(self.readings()[-1]["observation"], "locked", "the skipped run was not recorded")

    def test_a_reading_two_and_a_half_intervals_late_is_not_a_gap(self):
        self.bus(rc=1, err="timeout")
        self.tick()
        self.tick(minutes=12)
        self.tick(minutes=12)
        self.assertEqual(len(self.pushed()), 1, "12 minute spacing must be counted at a 5 minute interval")

    def test_readings_file_is_capped_by_size(self):
        self.env["DIRECTOR_WATCH_LOG_BYTES"] = "2000"
        self.bus("live")
        self.ticks(60)
        path = os.path.join(self.env["DIRECTOR_WATCH_STATE"], "readings.jsonl")
        self.assertLessEqual(os.path.getsize(path), 2000, "the readings file grew past its cap")
        self.assertEqual(self.readings()[-1]["t"], "2027-01-15T13:00:00Z", "the newest reading was lost")

    def assert_clean(self, out):
        with open(self.env["DIRECTOR_WATCH_TOPIC_FILE"]) as fh:
            self.assertNotIn(fh.read().strip(), out + json.dumps(self.readings()), "private value in output")
        self.assertNotIn("Traceback", out, "a traceback was printed")

    def stall_run(self, clean=True):
        self.bus("stalled")
        out, r = "", None
        for _ in range(8):
            r = self.tick()
            out += r.stdout + r.stderr
        if clean:
            self.assert_clean(out)
        r.all_output = out
        return r

    def test_server_setting_is_checked_for_a_scheme(self):
        self.env["DIRECTOR_WATCH_SERVER"] = "127.0.0.1:%d" % self.srv.server_port
        r = self.stall_run()
        self.assertEqual(r.returncode, 1, "a server setting with no scheme was not refused")
        self.assertIn("server setting", r.stderr, "the run must say to check the server setting")

    def test_server_setting_is_checked_for_plain_http_off_loopback(self):
        self.env["DIRECTOR_WATCH_SERVER"] = "http://push.invalid"
        self.bus("live")
        r = self.tick()
        self.assertEqual(r.returncode, 1, "a refused server setting must fail the run at once")
        self.assertIn("server setting", r.stderr)

    def test_server_setting_redirects_are_not_followed(self):
        self.srv.mode = "redirect"
        self.assertEqual(self.stall_run().returncode, 1, "a redirect was counted as a sent push")

    def test_server_setting_reply_that_is_not_http_is_a_failed_push(self):
        self.srv.mode = "garbled"
        r = self.stall_run(clean=False)
        self.assertIn("push failed", r.stderr, "a reply that is not HTTP must be reported as a failed push")
        self.assertEqual(r.returncode, 1, "a reply that is not HTTP must fail the run")
        self.assert_clean(r.all_output)

    def test_a_topic_file_that_is_a_link_is_refused(self):
        path = self.env["DIRECTOR_WATCH_TOPIC_FILE"]
        os.rename(path, path + ".real")
        os.symlink(path + ".real", path)
        self.bus("stalled")
        for _ in range(8):
            r = self.tick()
        self.assertEqual(self.pushed(), [], "a linked topic file was used")
        self.assertEqual(r.returncode, 1)

    # one stubbed row per observation
    def test_each_observation_is_recorded(self):
        for want, kw, cues in (
            ("healthy", {}, ("live",)),
            ("stalled", {}, ("stalled",)),
            ("unknown", {}, ("unverified",)),
            ("unknown", {}, ("",)),
            ("absent", {}, ()),
            ("absent", {"fresh": False}, ("live",)),
            ("bus-unreachable", {"rc": 1, "err": "global presence bucket: timeout"}, ()),
            ("local-broker-down", {"rc": 3}, ()),
            ("refused", {"rc": 1, "err": "nats: permissions violation"}, ()),
            ("reader-error", {"rc": 2}, ()),
        ):
            with self.subTest(want=want, cues=cues, kw=kw):
                self.bus(*cues, **kw)
                self.tick()
                got = self.readings()
                self.assertTrue(got, "no reading recorded")
                self.assertEqual(got[-1]["observation"], want)

    def test_a_reader_that_cannot_see_fails_the_run(self):
        for kw in ({"rc": 2}, {"rc": 3}, {"rc": 1, "err": "authorization violation"}):
            self.bus(**kw)
            self.assertEqual(self.tick().returncode, 1, "a blind reader must not exit 0: %r" % kw)
        self.bus("live")
        self.assertEqual(self.tick().returncode, 0)

    def test_stalled_pushes_once_after_thirty_observed_minutes(self):
        self.bus("stalled")  # the bus program runs and the row is fresh
        self.ticks(6)  # first sight plus 25 minutes
        self.assertEqual(self.pushed(), [], "pushed before 30 minutes")
        self.ticks(1)
        self.assertEqual(len(self.pushed()), 1, "no push at 30 minutes")
        self.assertRegex(self.pushed()[0],
                         r"^director has not read its mail since \d{4}-\d\d-\d\d \d\d:\d\d UTC$")
        self.ticks(5)
        self.assertEqual(len(self.pushed()), 1, "pushed again for one event")

    def test_one_recovery_push_and_a_restart_repeats_nothing(self):
        self.bus()  # absent; every tick is a new process, so state is what carries
        self.ticks(10)
        self.bus("live")
        self.ticks(3)
        self.assertEqual(len(self.pushed()), 2,
                         "one push for the event and one for the recovery: %r" % self.pushed())
        self.assertIn("reading its mail again", self.pushed()[1])

    def test_short_stall_and_unknown_push_nothing(self):
        self.bus("stalled")
        self.ticks(4)
        self.bus("live")
        self.ticks(3)
        self.bus("stalled")
        self.ticks(4)
        self.bus("unverified")
        self.ticks(20)
        self.assertEqual([p for p in self.pushed() if "has not read its mail" in p], [])
        self.assertTrue(self.readings(), "nothing recorded")

    def test_bus_unreachable_pushes_after_fifteen_minutes_and_recovers(self):
        self.bus(rc=1, err="timeout")
        self.ticks(3)
        self.assertEqual(self.pushed(), [], "pushed before 15 minutes")
        self.ticks(1)
        self.assertEqual(len(self.pushed()), 1, "no push at 15 minutes")
        self.assertTrue(self.pushed()[0].startswith("the bus on hubhost has been unreachable since "))
        self.bus("live")
        self.ticks(3)
        self.assertEqual(len(self.pushed()), 2, self.pushed())
        self.assertIn("reachable again", self.pushed()[1])

    def test_clock_jump_over_sleep_is_a_gap_and_not_an_outage(self):
        self.bus(rc=1, err="timeout")
        self.tick()
        self.tick(minutes=180)  # the host slept
        self.assertEqual(self.pushed(), [], "a wake rang the phone")
        self.assertIn("gap", [r.get("observation") for r in self.readings()],
                      "a sleep must be recorded as a gap")
        self.ticks(2)
        self.assertEqual(self.pushed(), [], "slept time was counted")
        self.ticks(1)
        self.assertEqual(len(self.pushed()), 1, "observed time across a gap was lost")

    def test_failed_push_is_recorded_and_retried_once_delivered(self):
        self.srv.fail = True
        self.bus("stalled")
        self.ticks(6)
        r = self.tick()
        self.assertNotEqual(r.returncode, 0, "a failed push must not exit 0")
        self.assertIn("push failed", r.stderr, "a failed push must be said on stderr")
        self.assertIn("push-failed", [x.get("observation") for x in self.readings()])
        self.srv.fail = False
        self.ticks(3)
        self.assertEqual(len(self.pushed()), 1, self.pushed())

    def test_topic_is_private_and_never_in_output_or_records(self):
        path = self.env["DIRECTOR_WATCH_TOPIC_FILE"]
        self.assertTrue(os.path.exists(path), "topic-init wrote no file")
        self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o600)
        with open(path) as fh:
            topic = fh.read().strip()
        self.assertGreaterEqual(len(topic), 32)
        self.assertEqual(self.run_watch(T0, "topic-show").stdout.strip(), topic)
        before = topic
        self.run_watch(T0, "topic-init")
        with open(path) as fh:
            self.assertEqual(fh.read().strip(), before, "topic-init replaced a topic")
        self.srv.fail = True
        self.bus("stalled")
        out = ""
        for _ in range(8):
            r = self.tick()
            out += r.stdout + r.stderr
        self.assertIn("push failed", out)
        self.assertNotIn(topic, out + json.dumps(self.readings()))
        self.srv.fail = False
        self.tick()
        self.assertEqual(self.srv.got[0][0], "/" + topic)

    def test_a_readable_topic_file_is_refused(self):
        path = self.env["DIRECTOR_WATCH_TOPIC_FILE"]
        self.assertTrue(os.path.exists(path), "topic-init wrote no file")
        os.chmod(path, 0o644)
        self.bus("stalled")
        r = None
        for _ in range(7):
            r = self.tick()
        self.assertEqual(self.pushed(), [])
        self.assertIn("readable by others", r.stderr)


    # --- the daily test of the path to the push server ---

    def counted(self):
        """Count the connections the stub server accepts."""
        seen = []
        real = self.srv.get_request

        def get_request():
            got = real()
            seen.append(1)
            return got

        self.srv.get_request = get_request
        return seen

    def probe_failures(self):
        return [r for r in self.readings() if r["observation"] == "probe-failed"]

    def closed_server(self):
        s = socket.socket()
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
        s.close()
        return "http://127.0.0.1:%d" % port

    def test_the_path_is_tested_once_a_day_with_no_request(self):
        seen = self.counted()
        self.bus("live")
        self.ticks(3)
        time.sleep(0.2)
        self.assertEqual(len(seen), 1, "one test on the first run and none in the next ten minutes")
        self.assertEqual(self.pushed(), [])
        self.tick(23 * 60)
        time.sleep(0.2)
        self.assertEqual(len(seen), 1, "23 hours later it is not yet tested again")
        self.tick(60)
        time.sleep(0.2)
        self.assertEqual(len(seen), 2, "a day later the path is tested again")

    def test_the_first_failed_test_fails_the_run(self):
        self.bus("live")
        self.env["DIRECTOR_WATCH_SERVER"] = self.closed_server()
        codes = [self.tick().returncode for _ in range(2)]
        self.assertEqual(codes, [1, 1], "a run with no good test behind it must not succeed")
        self.assertEqual(len(self.probe_failures()), 2, "a failed test is tried again on every run")

    def test_a_good_test_after_a_failure_clears_it(self):
        self.bus("live")
        good = self.env["DIRECTOR_WATCH_SERVER"]
        self.env["DIRECTOR_WATCH_SERVER"] = self.closed_server()
        self.assertEqual(self.tick().returncode, 1, "the failed test fails the run")
        self.env["DIRECTOR_WATCH_SERVER"] = good
        seen = self.counted()
        self.assertEqual(self.tick().returncode, 0, "the next good test clears the failure")
        self.assertEqual(self.tick().returncode, 0, "and the run stays good")
        time.sleep(0.2)
        self.assertEqual(len(seen), 1, "after the good test the next one is a day away")

    def test_a_changed_server_is_tested_at_once(self):
        self.bus("live")
        self.assertEqual(self.tick().returncode, 0)
        self.env["DIRECTOR_WATCH_SERVER"] = self.closed_server()
        self.assertEqual(self.tick().returncode, 1, "a good test of the old server says nothing of the new one")
        self.assertEqual(len(self.probe_failures()), 1, "the new server is tested on the next run")

    def test_a_silent_server_does_not_hold_the_run(self):
        quiet = socket.socket()
        self.addCleanup(quiet.close)
        quiet.bind(("127.0.0.1", 0))
        quiet.listen(8)
        self.env["DIRECTOR_WATCH_SERVER"] = "https://127.0.0.1:%d" % quiet.getsockname()[1]
        self.bus("live")
        started = time.monotonic()
        self.assertEqual(self.tick().returncode, 1, "a server that never answers fails the run")
        took = time.monotonic() - started
        self.assertGreater(took, 8, "the test waits about ten seconds for an answer")
        self.assertLess(took, 18, "and then gives up")
        self.assertEqual(len(self.probe_failures()), 1, "a server that never answers is a failed test")
        self.assertIn("healthy", [r["observation"] for r in self.readings()], "the reading was still taken")

    def tls_server(self, connections, name="IP:127.0.0.1"):
        """A TLS listener with a self-signed certificate. Returns the certificate's path, what each
        connection sent after its handshake, and the thread."""
        cert, key = os.path.join(self.dir, "c.pem"), os.path.join(self.dir, "k.pem")
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2",
                        "-subj", "/CN=localhost", "-addext", "subjectAltName=" + name,
                        "-keyout", key, "-out", cert], check=True, capture_output=True, timeout=60)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(cert, key)
        listener = socket.socket()
        self.addCleanup(listener.close)
        listener.bind(("127.0.0.1", 0))
        listener.listen(connections)
        listener.settimeout(30)
        got = []

        def serve():
            for _ in range(connections):
                try:
                    raw, _ = listener.accept()
                    raw.settimeout(10)
                    with context.wrap_socket(raw, server_side=True) as tls:
                        got.append(tls.recv(4096))
                except OSError as e:
                    got.append(type(e).__name__)

        thread = threading.Thread(target=serve, daemon=True)
        thread.start()
        self.env["DIRECTOR_WATCH_SERVER"] = "https://127.0.0.1:%d" % listener.getsockname()[1]
        return cert, got, thread

    def test_the_test_is_a_tls_handshake_that_sends_nothing(self):
        cert, got, thread = self.tls_server(1)
        self.env["SSL_CERT_FILE"] = cert
        self.bus("live")
        self.assertEqual(self.tick().returncode, 0)
        thread.join(30)
        self.assertEqual(got, [b""], "a handshake, then a close with no request")
        self.assertEqual(self.probe_failures(), [])

    def test_a_certificate_that_is_not_trusted_fails_the_test(self):
        self.tls_server(3)
        self.bus("live")
        codes = [self.tick().returncode for _ in range(3)]
        self.assertEqual(codes, [1, 1, 1], "an untrusted certificate fails every run")
        self.assertEqual(len(self.probe_failures()), 3, "each untrusted certificate is a failed test")

    def test_a_certificate_for_another_host_name_is_refused(self):
        cert, _, _ = self.tls_server(1, "DNS:other.example")
        self.env["SSL_CERT_FILE"] = cert
        self.bus("live")
        self.assertEqual(self.tick().returncode, 1, "a trusted certificate for another host is no good test")
        self.assertEqual([r["error"] for r in self.probe_failures()], ["SSLCertVerificationError"],
                         "the certificate's name is checked")

if __name__ == "__main__":
    unittest.main()
