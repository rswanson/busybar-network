# busybar-network

Live internet speed from a UniFi router on a [BUSY Bar](https://busy.app).

![A BUSY Bar display with 87.4 Mb down, 612 Kb up, and a graph of the download rate](docs/display.png)

- The numbers are the current download and upload rates of your internet connection. They are not speed test results.
- Each number selects its own unit: Kb, Mb or Gb for each second (bits, not bytes).
- The graph shows the recent download rates, with the newest at the right. The highest rate in view has the full height.
- The rates are an app in the **Apps** list of the bar. You select on the bar when to show them, and other apps stay available.
- An active BUSY timer keeps the display. The rates come back when the timer ends.

There are two parts:

- A small app on the bar. It is in the program, and the setup installs it.
- A program on a computer in your network. It reads the router and sends the display to the bar, but only while the app is open.

The bar cannot read the router itself, so the computer must stay on. The bar does not store the router keys and does not connect to the computer. The program does not use a cloud service.

## Requirements

- A UniFi router with UniFi OS and the Network application. It must accept a local API key.
- A BUSY Bar that the computer can reach on the network. The app was tested with firmware 1.6.2.
- [Go](https://go.dev/dl/) 1.26 or later to build the program. Go 1.21 or later can download the correct version automatically.
- Linux with systemd, if you want to use the service file.

The program was tested with a Dream Router 7 on UniFi OS 6.0.19. It reads the UniFi site with the name `default`.

## Installation

1. Install the program in `~/go/bin`:

   ```sh
   go install github.com/rswanson/busybar-network@latest
   ```

2. In UniFi Network, open **Settings**, find **Integrations**, and create an API key. UniFi shows the key only one time.
3. On the bar, open **SETTINGS > Wi-Fi**. Turn on the HTTP API, set an access key, and find the IP address.
4. Give the bar a fixed IP address in UniFi, so that the address does not change.
5. Run the setup:

   ```sh
   ~/go/bin/busybar-network setup
   ```

6. Start the program with `busybar-network run`, or [as a service](#run-as-a-service).
7. On the bar, set the mode selector to **Apps**, select **Network speed**, and select **Start**. Press **Back** to close the app.

The setup tests the router and installs the app on the bar before it saves the settings. To change one setting later, run the setup again and press Enter to keep each saved value.

## Faster updates with SNMP (optional)

Without SNMP, the program reads the rates from the UniFi API. The API can give new rates only every 30 seconds.
With SNMP, the program reads the byte counters of the internet port, which change every 5 seconds.

1. In UniFi Network, search the settings for **SNMP**. Turn on version 3 only. Versions 1 and 2c do not use encryption.
2. Set a user name and a password.
3. Run the setup again and type the SNMP user name and password.

The program still needs the API key, because it asks UniFi which port is the internet port.

## Commands

| Command | Function |
| --- | --- |
| `busybar-network setup` | Ask for the addresses and keys, test them, save them, and install the app on the bar |
| `busybar-network install` | Install or update the app on the bar |
| `busybar-network watch` | Print the router rates and do not use the bar |
| `busybar-network run` | Send the rates to the app on the bar until you stop the program |

## Run as a service

The service file is for systemd and expects the program in `~/go/bin`. In a clone of this repository, run:

```sh
mkdir -p ~/.config/systemd/user
cp busybar-network.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now busybar-network
```

A user service stops when you log out. To keep it on and start it at boot, run `loginctl enable-linger`.

To read the log, run `journalctl --user -u busybar-network`.

## Update from a version without the app

Run `go install github.com/rswanson/busybar-network@latest` and `busybar-network install`, then restart the service.

## Troubleshooting

| Symptom | Cause and solution |
| --- | --- |
| The display shows `--` | The router does not answer or refuses the key. Read the log. |
| The app shows `Waiting...` | The program does not run or cannot reach the bar. Read the log. The bar removes the rates after 15 seconds without an update. |
| `status=403` in the log | The bar refuses the access key. Run the setup again. |
| The numbers change slowly | The router decides when it has new rates. In tests, the API gave them every 5 to 30 seconds. Use SNMP for faster updates. |

The graph adds one column for each new pair of rates, so its time range also changes: from approximately 2.5 minutes to 15 minutes.

## Security

- The keys are in `~/.config/busybar-network/config.json`. Only your user can read this file.
- The UniFi API key gives access to your router. Keep it as safe as a password.
- UniFi routers have a self-signed certificate, so the program does not verify it. Use the program only in a network that you trust.
- The connection to the bar is HTTP without encryption, because the bar has no HTTPS.

## Development

```sh
go vet ./...
go test ./...
```

The tests do not need a router or a bar. To see the display without a bar, use the [BUSY Bar Emulator](https://github.com/busy-app/busybar-emulator).

This project uses [busylib-go](https://github.com/lxdb/busylib-go) for the bar and [unpoller/unifi](https://github.com/unpoller/unifi) for the router. It is not an official product of BUSY or Ubiquiti.

## License

[MIT](LICENSE)
