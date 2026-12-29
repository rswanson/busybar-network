import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from unittest import mock

import busybar_network as app

HEALTH = {"data": [
    {"subsystem": "wlan", "rx_bytes-r": 1, "tx_bytes-r": 2},
    {"subsystem": "wan", "rx_bytes-r": 12_500_000, "tx_bytes-r": 125_000},
]}


class Rates(unittest.TestCase):
    def test_wan_bytes_become_megabits(self):
        self.assertEqual(app.parse_rates(HEALTH), (100.0, 1.0))

    def test_missing_wan_is_an_error_the_loop_handles(self):
        with mock.patch.object(app, "request", return_value={"data": []}):
            with self.assertRaises(app.FAILURES):
                app.read_rates({"router": "r", "router_key": "k"})

    def test_format(self):
        for value, expected in (
            (0, ("0", "Kb")), (0.0843, ("84", "Kb")), (0.9994, ("999", "Kb")), (0.9996, ("1.00", "Mb")),
            (3.14, ("3.14", "Mb")), (9.996, ("10.0", "Mb")), (99.94, ("99.9", "Mb")), (99.96, ("100", "Mb")),
            (934.4, ("934", "Mb")), (999.6, ("1.00", "Gb")), (2345, ("2.35", "Gb")),
        ):
            self.assertEqual(app.format_rate(value), expected)


class Frame(unittest.TestCase):
    def texts(self, rates):
        return {e["id"]: e["text"] for e in app.build_frame(rates)["elements"] if e["type"] == "text"}

    def test_down_and_up_are_not_swapped(self):
        texts = self.texts((934.4, 12.3))
        self.assertEqual((texts["down-value"], texts["up-value"]), ("934", "12.3"))

    def test_each_number_has_its_own_unit(self):
        texts = self.texts((20, 0.3))
        self.assertEqual((texts["down-unit"], texts["up-unit"]), ("Mb", "Kb"))

    def test_no_data_does_not_show_a_number(self):
        texts = self.texts(None)
        self.assertEqual((texts["down-value"], texts["up-value"]), ("--", "--"))

    def test_upload_text_is_not_cut_off(self):
        # Seen on the BUSY Bar emulator: 2 blank rows, then 7 rows for a digit. The display has 16 rows.
        value = next(e for e in app.build_frame((1, 2))["elements"] if e["id"] == "up-value")
        self.assertLessEqual(value["y"] + 2 + 7, 16)

    def test_elements_have_unique_ids_and_expire(self):
        elements = app.build_frame((1, 2))["elements"]
        self.assertEqual(len({e["id"] for e in elements}), len(elements))
        self.assertTrue(all(e["timeout"] == app.EXPIRY for e in elements))


class Graph(unittest.TestCase):
    def heights(self, history):
        return [e["height"] for e in app.graph(history)]

    def test_newest_is_at_the_right_and_the_peak_is_full_height(self):
        heights = self.heights([100, 50])
        self.assertEqual((len(heights), heights[-2:], heights[0]), (app.GRAPH_WIDTH, [16, 8], 1))

    def test_idle_traffic_stays_low(self):
        self.assertEqual(self.heights([0.05])[-1], 1)

    def test_missing_data_is_a_gap(self):
        self.assertEqual(self.heights([10, None, 10])[-3:], [16, 1, 16])

    def test_bars_stay_in_the_display_and_ids_do_not_change(self):
        full = app.graph(range(app.GRAPH_WIDTH))
        for e in full:
            self.assertEqual(e["y"] + e["height"], 16)
            self.assertLess(e["x"], 72)
        self.assertEqual([e["id"] for e in full], [e["id"] for e in app.graph([])])


class Bar(unittest.TestCase):
    config = {"bar": "b", "bar_key": "1234"}

    def draw_with_status(self, code):
        error = urllib.error.HTTPError("u", code, "m", {}, None)
        with mock.patch.object(app, "request", side_effect=error):
            app.draw(self.config, (1, 2))

    def test_busy_timer_conflict_is_ignored(self):
        self.draw_with_status(409)

    def test_other_errors_are_raised(self):
        with self.assertRaises(urllib.error.HTTPError):
            self.draw_with_status(403)


class Config(unittest.TestCase):
    def test_file_is_private(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "sub" / "config.json"
            with mock.patch.object(app, "CONFIG", path):
                app.save_config({"a": 1})
                self.assertEqual(path.stat().st_mode & 0o777, 0o600)
                self.assertEqual(app.load_config(), {"a": 1})


class Run(unittest.TestCase):
    def test_router_failure_shows_no_data_and_stop_clears_the_bar(self):
        calls = []

        class FakeBar(BaseHTTPRequestHandler):
            def reply(self):
                body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
                calls.append((self.command, self.path, self.headers["X-API-Token"], body))
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'{"result":"OK"}')

            do_POST = do_DELETE = reply

            def log_message(self, *_):
                pass

        server = HTTPServer(("127.0.0.1", 0), FakeBar)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "config.json"
            path.write_text(json.dumps({
                "router": "127.0.0.1:1", "router_key": "k",
                "bar": f"127.0.0.1:{server.server_port}", "bar_key": "1234",
            }))
            process = subprocess.Popen(
                [sys.executable, app.__file__, "run"], stdout=subprocess.PIPE, text=True,
                env={**os.environ, "BUSYBAR_NETWORK_CONFIG": str(path)})
            deadline = time.monotonic() + 10
            while not calls and time.monotonic() < deadline:
                time.sleep(0.05)
            process.send_signal(signal.SIGTERM)
            output, _ = process.communicate(timeout=10)
        server.shutdown()
        server.server_close()
        self.assertEqual(process.returncode, 0)
        self.assertIn("router:", output)
        self.assertIn(b'"--"', calls[0][3])
        self.assertEqual(calls[0][2], "1234")
        self.assertEqual(calls[-1][:2], ("DELETE", "/api/display/draw?application_name=network-speed"))


if __name__ == "__main__":
    unittest.main()
