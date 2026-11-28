# sonare-piped-host

Hosts Sonare's Piped backend on Android phones instead of a PC. No root needed.

A phone on any network (home Wi-Fi, another Wi-Fi or mobile data) runs:

- **Piped**, the vendored [sonare-piped-backend](https://github.com/Rajan694/sonare-piped-backend), on an in-memory database;
- **piped-proxy**, the media proxy;
- **bg-helper**, which makes PoTokens.

They are the same pinned images as the PC setup, unpacked and run under [proot](https://github.com/termux/proot). The phone publishes them through Tailscale Funnel on its own address, `https://sonare-host-<device>.<tailnet>.ts.net`. The Sonare backend sends Piped traffic to whichever phone is active, and falls back to a standby phone or the PC.

> **Status:** Termux hosting works (tested on a Realme X2, Android 11). The Android app is next.
> Setup and details: [docs/HOSTING-PHONE.md](docs/HOSTING-PHONE.md).

## Pieces

| Folder | What it is |
| --- | --- |
| `hostd/` | `sonare-hostd`, a Go daemon. It runs and watches the parts, serves the Funnel gate (checks `X-Sonare-Key`), runs health checks, downloads updates, coordinates handover with other phones, and serves the dashboard and API on port 8099. |
| `bundle/` | Exports the arm64 parts (the Temurin JRE, `piped.jar`, bg-helper, piped-proxy) from the pinned images into the release downloads. |
| `termux/` | Installer and `sonare-host` command for running on Termux. |
| `android/` | The Sonare Host app. It runs `sonare-hostd` in a foreground service and shows its dashboard. |

## How a phone takes over

1. On the new phone, tap **Connect**. If another phone is serving, the app asks before taking over.
2. The new phone starts its parts, passes its checks and gets its HTTPS certificate.
3. It claims the active role with the Sonare backend.
4. Only then does the old phone stop serving. Its gate answers 503 so the backend moves on straight away.

In **standby** mode a phone keeps running and is used only when the active phone is down.

## License

MIT. See [LICENSE](LICENSE). The Android app also ships proot (GPL-2.0) and talloc (LGPL-3.0) from [Termux's packages](https://github.com/termux/termux-packages). Their licenses come with the app.
