# busybar-network

This app shows the live internet download and upload rates on a BUSY Bar.
It reads the WAN rates from the UniFi router and draws them on the front display every 2 seconds.
The graph shows the download rate for approximately the last 2.5 minutes. The highest rate in view has the full height.
The units are Kb, Mb and Gb for each second (bits, not bytes). Each number uses the unit that shows the most detail.
It uses only the Python standard library.

- Clone this repository to `~/devel/busybar-network`. The service file uses this path.
- Set up: `python3 busybar_network.py setup`
- Print the rates only: `python3 busybar_network.py watch`
- Install the service: `ln -s ~/devel/busybar-network/busybar-network.service ~/.config/systemd/user/`, then `systemctl --user daemon-reload`
- Start at boot: `systemctl --user enable --now busybar-network`
- Stop: `systemctl --user stop busybar-network`
- Logs: `journalctl --user -u busybar-network`
- Tests: `python3 -m unittest`

The keys are in `~/.config/busybar-network/config.json`, which only the owner can read.
An active BUSY timer has a higher priority than this app and keeps the display.
If the router does not answer, the display shows `--`. If the app stops, the display clears.
