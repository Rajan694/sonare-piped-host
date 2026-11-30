# sonare-piped-host

Hosts Sonare's Piped backend on Android phones instead of a PC. No root needed.

A phone on any network (home Wi-Fi, another Wi-Fi or mobile data) runs:

- **Piped**, the vendored [sonare-piped-backend](https://github.com/Rajan694/sonare-piped-backend), on an in-memory database;
- **piped-proxy**, the media proxy;
- **bg-helper**, which makes PoTokens.

They are the same pinned images as the PC setup, unpacked and run under [proot](https://github.com/termux/proot) inside Termux. The phone publishes them through Tailscale Funnel on its own address, `https://sonare-host-<name>.<tailnet>.ts.net`. The Sonare backend sends Piped traffic to whichever phone is active, and falls back to a standby phone, then to the PC's `PIPED_API_URL`. The Sonare admin page (**Piped hosts**) shows every phone and can connect, disconnect, check and update it.

> **Status:** works on a Realme X2 (Android 11), serving production. One step is untested: the
> Sonare Host app installing Termux itself (that phone already had Termux).
> More detail: [docs/HOSTING-PHONE.md](docs/HOSTING-PHONE.md) and [docs/CONTROL-API.md](docs/CONTROL-API.md).

## Run Piped on a new phone

### Before you start

- **A phone:** Android 7 or newer, 64-bit ARM (almost every phone since about 2017), about 3 GB of RAM and about
  2.5 GB free. Keep it on a charger.
- **The Piped key:** `PIPED_KEY` from `sonare-piped-backend/.env` on the PC, the same value Render has. Keep a copy
  somewhere safe, such as a password manager, so you have it once the PC no longer hosts Piped.
- **The Tailscale account** your other phones use.

### 1. Install the app

On the new phone, download
**[sonare-host.apk](https://github.com/Rajan694/sonare-piped-host/releases/latest/download/sonare-host.apk)**
(always the newest; it is also the first link in each [release](https://github.com/Rajan694/sonare-piped-host/releases/latest)'s
notes). Install it. Allow your browser to install apps if Android asks, and tap **Install anyway** if Play Protect warns.

### 2. Follow the app's setup screen, top to bottom

1. **Name the phone**, for example "Pixel 6". Its address becomes `sonare-host-pixel-6`, and it can't be changed later.
2. **Install** Termux, Termux:Boot and Termux:API.
   - The first time, allow Sonare Host to install apps, then come back and tap **Install** again.
   - Approve Android's installer screen each time.
3. Tap **Allow**, so Sonare Host can control Termux.
4. Tap **Copy command & open Termux**.
   - Wait for Termux's `$` prompt; the first launch takes a moment.
   - Long-press → **Paste**, then press Enter.
   - When it says sonare-hostd is running, go back to the app and tap **Check again**.
5. **Keep it running:**
   - Set Termux and Termux:Boot to **Unrestricted** battery.
   - On realme, OPPO, Xiaomi or vivo, also allow **Auto-launch**.
   - Tap **Open Termux:Boot once**.
   - Turn on **keep Wi-Fi on during sleep**.
   - On Android 12 or newer: Developer options → **Disable child process restrictions**.
   - Then tick **I've done this**.

### 3. Finish on the dashboard

1. **Sign in to Tailscale:** tap the link the dashboard shows, sign in with your account and approve the phone.
2. **Disable key expiry:** in the [Tailscale admin console](https://login.tailscale.com/admin/machines), open
   `sonare-host-<name>` and choose **Disable key expiry**. Otherwise it signs out after 180 days.
3. **Piped key:** paste it into the key field and press **Save**.
4. **Choose its role:**
   - **Main phone:** just press **Connect**. It takes over, and the old phone stops serving.
   - **Backup (standby):** first run this in Termux, then press **Connect**:
     ```bash
     sonare-host setup --mode standby && sonare-host restart
     ```
5. **The first Connect** downloads about 240 MB of parts, starts them and runs the checks. When the status bar says
   **Serving Piped**, you're done.

### 4. Check it

- **sonare.vip/admin → Piped hosts** lists the new phone as active or standby. Open it for live status.
- https://api.sonare.vip/api/v1/healthz names the phone currently serving (`pipedHost`).

### Retiring a phone

On the admin page, press **Disconnect**, then **Remove**. You can also delete its machine in the Tailscale admin console.

### Good to know

- **Wi-Fi is best.** On mobile data, each web play costs the phone about 8 MB.
- **It looks after itself.** After a reboot the phone starts serving again by itself (Termux:Boot), and the app
  doesn't need to stay open.
- **Keep a standby phone** once the PC no longer hosts Piped, ideally on a different network, so the backend has
  somewhere to go if the main phone fails.
- **If the app can't install Termux**, install Termux, Termux:Boot and Termux:API from their GitHub releases by hand,
  all three from the same place. Then continue from the **Allow** step.
- **Without the app:** in Termux, run
  `curl -fsSL https://github.com/Rajan694/sonare-piped-host/releases/latest/download/install.sh | bash`, then use
  `sonare-host status` and `sonare-host open`
  (see [docs/HOSTING-PHONE.md](docs/HOSTING-PHONE.md#set-up-by-hand)).

## Pieces

| Folder | What it is |
| --- | --- |
| `hostd/` | `sonare-hostd`, a Go daemon:<br>• runs and watches the parts<br>• serves the Funnel gate, which checks `X-Sonare-Key`, plus the backend's `/_sonare/*` control API<br>• runs health checks and downloads updates<br>• reports battery, network and data used<br>• serves the dashboard and API on port 8099<br>Build it with `hostd/build.sh`, not plain `go build`. |
| `bundle/` | Exports the arm64 parts (the Temurin JRE, `piped.jar`, bg-helper, piped-proxy) from the pinned images into the release downloads. |
| `termux/` | The installer and the `sonare-host` command, for running in Termux. |
| `android/` | The Sonare Host app. It installs Termux and its add-ons, sets sonare-hostd up in Termux, and shows its dashboard with Connect / Disconnect. |

## How a phone takes over

1. On the new phone, press **Connect**, in the app or on the admin page.
2. It starts its parts, passes its checks and gets its HTTPS certificate.
3. It claims the active role with the Sonare backend.
4. The backend sends traffic to it from then on and marks the old phone released. The old phone stops serving the
   next time it talks to the backend, or when you press Disconnect on it.

In **standby** mode a phone keeps running and is used only when the active phone is down.

## License

MIT. See [LICENSE](LICENSE). Termux, proot and the Termux add-ons the app installs come from
[Termux](https://github.com/termux) under their own licenses.
