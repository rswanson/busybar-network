#!/usr/bin/env python3
"""Show the live internet download and upload rates on a BUSY Bar.

  busybar_network.py setup   ask for the addresses and keys, test them, save them
  busybar_network.py watch   print the router rates and do not use the bar
  busybar_network.py run     send the rates to the bar until stopped
"""
import getpass
import json
import os
import signal
import ssl
import sys
import time
import urllib.error
import urllib.request
from collections import deque
from pathlib import Path

CONFIG = Path(os.environ.get("BUSYBAR_NETWORK_CONFIG", "~/.config/busybar-network/config.json")).expanduser()
APP = "network-speed"
INTERVAL = 2  # seconds between updates
TIMEOUT = 5  # seconds for each HTTP request
EXPIRY = 15  # the bar removes the display after this time if the app stops

# The built-in bar apps have priority 10 and an active BUSY timer has priority 90.
PRIORITY = 20

DOWN = "#40C8FFFF"
UP = "#FFA030FF"
GREY = "#909090FF"
BASELINE = "#303030FF"

# The graph is at the right of the display. The router usually gives a new rate
# every 5 seconds, so 31 columns show approximately 2.5 minutes.
GRAPH_X, GRAPH_WIDTH, HEIGHT = 41, 31, 16
GRAPH_MIN_SCALE = 1.0  # Mbps for a full-height bar, at minimum, so that idle traffic stays low

# The router has a self-signed certificate, so the certificate is not verified.
ROUTER_TLS = ssl.create_default_context()
ROUTER_TLS.check_hostname = False
ROUTER_TLS.verify_mode = ssl.CERT_NONE

FAILURES = (OSError, ValueError, LookupError, TypeError)


def request(method, url, headers, body=None, context=None):
    data = None if body is None else json.dumps(body).encode()
    if data is not None:
        headers = {**headers, "Content-Type": "application/json"}
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    with urllib.request.urlopen(req, timeout=TIMEOUT, context=context) as response:
        return json.load(response)


def parse_rates(health):
    """Return (download, upload) in Mbps. The router reports bytes for each second."""
    wan = next(s for s in health["data"] if s["subsystem"] == "wan")
    return wan["rx_bytes-r"] * 8 / 1e6, wan["tx_bytes-r"] * 8 / 1e6


def read_rates(config):
    url = f"https://{config['router']}/proxy/network/api/s/default/stat/health"
    try:
        return parse_rates(request("GET", url, {"X-API-KEY": config["router_key"]}, context=ROUTER_TLS))
    except StopIteration:
        raise ValueError("the router gave no WAN data") from None


def format_rate(mbps):
    """Return (value, unit) with the unit that gives up to three useful digits."""
    if mbps < 0.9995:
        return f"{mbps * 1000:.0f}", "Kb"
    if mbps < 9.995:
        return f"{mbps:.2f}", "Mb"
    if mbps < 99.95:
        return f"{mbps:.1f}", "Mb"
    if mbps < 999.5:
        return f"{mbps:.0f}", "Mb"
    return f"{mbps / 1000:.2f}", "Gb"


def arrow(name, y, color, up):
    """A 5x7 arrow, made of rectangles because the bar fonts are ASCII only."""
    head = [(2, 0, 1), (1, 1, 3), (0, 2, 5)] if up else [(0, 4, 5), (1, 5, 3), (2, 6, 1)]
    shaft = (2, 3 if up else 0, 1, 4)
    boxes = [(x, dy, w, 1) for x, dy, w in head] + [shaft]
    return [
        {
            "id": f"{name}-arrow-{i}", "type": "rectangle", "align": "top_left",
            "x": x, "y": y + dy, "width": w, "height": h,
            "fill": "solid", "fill_colors": [color], "border_width": 0,
        }
        for i, (x, dy, w, h) in enumerate(boxes)
    ]


def text(name, value, x, y, color, font="normal", align="top_left"):
    return {"id": name, "type": "text", "text": value, "x": x, "y": y, "color": color, "font": font, "align": align}


def graph(history):
    """Return one bar for each column, newest at the right. The highest rate in view has the full height.

    All columns are always sent, because the bar keeps an element until the same id replaces it.
    """
    columns = [None] * (GRAPH_WIDTH - len(history)) + list(history)
    scale = max([GRAPH_MIN_SCALE] + [rate for rate in columns if rate is not None])
    elements = []
    for i, rate in enumerate(columns):
        height = max(1, round((rate or 0) / scale * HEIGHT))
        elements.append({
            "id": f"graph-{i}", "type": "rectangle", "align": "top_left",
            "x": GRAPH_X + i, "y": HEIGHT - height, "width": 1, "height": height,
            "fill": "solid", "fill_colors": [DOWN if height > 1 else BASELINE], "border_width": 0,
        })
    return elements


def build_frame(rates, history=()):
    """Return the draw request for the 72x16 front display. rates is None if there is no data."""
    elements = graph(history)
    # The bar draws two blank rows above the text, so the text starts higher than its row.
    for name, y, color, up in (("down", 0, DOWN, False), ("up", 8, UP, True)):
        value, unit = ("--", "Mb") if rates is None else format_rate(rates[up])
        elements += arrow(name, y, color if rates else GREY, up)
        elements.append(text(f"{name}-value", value, 29, y - 2, color if rates else GREY, align="top_right"))
        elements.append(text(f"{name}-unit", unit, 30, y, GREY, font="small"))
    for element in elements:
        element["timeout"] = EXPIRY
    return {"application_name": APP, "priority": PRIORITY, "elements": elements}


def bar_request(config, method, path, body=None):
    headers = {"X-API-Token": config["bar_key"]} if config["bar_key"] else {}
    return request(method, f"http://{config['bar']}/api/{path}", headers, body)


def draw(config, rates, history=()):
    try:
        bar_request(config, "POST", "display/draw", build_frame(rates, history))
    except urllib.error.HTTPError as error:
        if error.code != 409:  # 409: a BUSY timer has the display
            raise


def clear(config):
    bar_request(config, "DELETE", f"display/draw?application_name={APP}")


def load_config():
    try:
        return json.loads(CONFIG.read_text())
    except FileNotFoundError:
        sys.exit(f"There is no configuration at {CONFIG}. Run: busybar_network.py setup")


def save_config(config):
    CONFIG.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    new = CONFIG.with_suffix(".new")
    new.unlink(missing_ok=True)
    with os.fdopen(os.open(new, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as file:
        json.dump(config, file, indent=2)
    new.replace(CONFIG)


def setup():
    config = {"router": input("Router address [192.168.10.1]: ").strip() or "192.168.10.1"}
    config["router_key"] = getpass.getpass("UniFi API key (hidden): ").strip()
    try:
        down, up = read_rates(config)
    except FAILURES as error:
        sys.exit(f"The router test failed: {error}. Nothing was saved.")
    print(f"Router OK: {down:.1f} Mbps down, {up:.1f} Mbps up")
    config["bar"] = input("BUSY Bar IP address: ").strip()
    config["bar_key"] = getpass.getpass("BUSY Bar access key (hidden, empty if none): ").strip()
    try:
        draw(config, (down, up))
    except FAILURES as error:
        sys.exit(f"The bar test failed: {error}. Nothing was saved.")
    save_config(config)
    print(f"Bar OK. Saved to {CONFIG}")


def watch():
    config = load_config()
    while True:
        down, up = read_rates(config)
        print(f"{time.strftime('%H:%M:%S')}  down {down:8.2f}  up {up:8.2f} Mbps", flush=True)
        time.sleep(INTERVAL)


def run():
    config = load_config()
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
    problems = {}
    history = deque(maxlen=GRAPH_WIDTH)
    last = None

    def attempt(name, action):
        """Do the action. Log a problem one time when it starts and one time when it ends."""
        try:
            result = action()
        except FAILURES as error:
            if problems.get(name) != str(error):
                print(f"{name}: {error}", flush=True)
            problems[name] = str(error)
            return None
        if problems.pop(name, None):
            print(f"{name}: OK again", flush=True)
        return result

    print("Started", flush=True)
    try:
        while True:
            started = time.monotonic()
            rates = attempt("router", lambda: read_rates(config))
            if rates != last:  # the router repeats a rate until it has a new one
                history.append(rates and rates[0])
                last = rates
            attempt("bar", lambda: draw(config, rates, history))
            time.sleep(max(0, INTERVAL - (time.monotonic() - started)))
    finally:
        attempt("bar", lambda: clear(config))


if __name__ == "__main__":
    commands = {"setup": setup, "watch": watch, "run": run}
    if len(sys.argv) != 2 or sys.argv[1] not in commands:
        sys.exit(__doc__)
    try:
        commands[sys.argv[1]]()
    except KeyboardInterrupt:
        pass
