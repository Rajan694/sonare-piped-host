# Hosting Piped on a phone

A spare Android phone can host Sonare's Piped backend instead of the PC: no root and no Docker. It
can be on home Wi-Fi, another Wi-Fi or mobile data. Each phone gets its own permanent address,
`https://sonare-host-<name>.<tailnet>.ts.net`, and the Sonare backend uses whichever phone is
active. If that phone goes away, the backend falls back to a standby phone, then to the PC's
Piped (`PIPED_API_URL`).

## What a phone needs

- **Android 7 or newer, 64-bit ARM.** Tested on a Realme X2 (Android 11, kernel 4.14).
- **Memory and storage:** about 3 GB of RAM, and about 2.5 GB free for the parts once unpacked.
- **Termux, Termux:Boot and Termux:API**, all from the same source: F-Droid, or the termux-app,
  termux-boot and termux-api GitHub releases. Not the Play Store build.
- **Your Tailscale account**, the one the PC's `sonare-piped` machine uses.
- **The `PIPED_KEY`** from `sonare-piped-backend/.env` on the PC.

## Set up with the Sonare Host app (easiest)

Install [`sonare-host.apk`](https://github.com/Rajan694/sonare-piped-host/releases/latest/download/sonare-host.apk)
(the newest release's; CI builds it, signed with the Sonare upload key) and open it. It walks through each step and ticks it off:

1. **Termux, Termux:Boot and Termux:API.** The app downloads the pinned GitHub builds, checks
   their SHA-256 and opens Android's installer for each. Allow Sonare Host to install apps when
   asked, and approve Play Protect's warning.
2. **Let Sonare Host control Termux:** tap Allow.
3. **Install sonare-host in Termux:** *Copy command & open Termux*, then paste it in Termux
   (long-press → Paste) and press Enter. It runs the installer below without questions, using the
   phone name from the app.
4. **Keep it running:** the app links each battery and auto-launch setting, and opens Termux:Boot
   once.

Then the app shows the dashboard, with a status bar and **Connect / Disconnect**:
- sign the phone in to Tailscale with the link on the dashboard;
- paste the Piped key into the dashboard;
- press Connect.

The app only steers Termux: sonare-hostd keeps running (and starts at boot) whether or not the
app is open.

## Set up by hand

In Termux:

```bash
curl -fsSL https://github.com/Rajan694/sonare-piped-host/releases/latest/download/install.sh | bash
```

The installer:
- installs proot, termux-api and curl;
- downloads `sonare-hostd` and checks its checksum;
- asks for a name for the phone and for `PIPED_KEY`;
- adds a Termux:Boot hook;
- starts the daemon.

Then:

1. `sonare-host status` prints a Tailscale sign-in link. Open it and approve the phone.
2. In the [Tailscale admin console](https://login.tailscale.com/admin/machines), open
   `sonare-host-<name>` and choose **Disable key expiry**. Otherwise it signs out after 180 days.
3. `sonare-host open` opens the dashboard. Press **Connect**. The first time, it downloads about
   240 MB of parts, starts them and runs the checks. Then the phone claims the active role.
4. Once, in Android settings:
   - **Battery:** set Termux and Termux:Boot to *Unrestricted* or *Don't optimise*.
   - **realme/OPPO/Xiaomi:** also allow *Auto-launch*.
   - **Termux:Boot:** open the app once, so it can run at boot.
   - **Wi-Fi:** turn on *keep Wi-Fi on during sleep*.
   - **Android 12+:** turn off the child-process limit. Use Developer options → *Disable child
     process restrictions*, or run
     `adb shell settings put global settings_enable_monitor_phantom_procs false`.

## Day to day

| What | Command |
| --- | --- |
| Dashboard | `sonare-host open` |
| What's running | `sonare-host status` |
| Start or stop serving | `sonare-host connect` / `sonare-host disconnect` |
| Run the Piped checks | `sonare-host check` |
| Logs | `sonare-host logs [hostd\|piped\|bg-helper\|piped-proxy\|tailscale]` |
| New parts (after a Piped bump) | `sonare-host update` |
| Stop or start the daemon | `sonare-host stop` / `sonare-host start` |

A phone that was serving starts serving again after a reboot (Termux:Boot) or a daemon restart.

## From the Sonare admin page

The admin page's **Piped hosts** screen lists every phone with its role, health, network,
battery and data used. It can Connect, Disconnect, Run checks, Update parts, Make active or
standby, and Remove. The backend reaches each phone through its Funnel address; see
[CONTROL-API.md](CONTROL-API.md).

## Moving to another phone

Set the new phone up as above and press **Connect** there:
1. It starts, passes its checks and claims the active role.
2. The backend sends traffic to it from then on.
3. The old phone hears about it the next time it talks to the backend, and its gate answers 503
   from the moment it is released.

Nothing changes on Render: the backend keeps a list of phones, so no address needs updating.
`setup --mode standby` keeps a phone running as a spare instead.

## What runs on the phone

| Part | Listens on | From |
| --- | --- | --- |
| piped | 127.0.0.1:18090 | `piped.jar`, built from sonare-piped-backend, on the Temurin 21 image; in-memory HSQLDB |
| piped-proxy | 127.0.0.1:18091 | the pinned `1337kavin/piped-proxy` image |
| bg-helper | 127.0.0.1:3000 | the pinned `1337kavin/bg-helper-server` image |
| sonare-hostd | Funnel :443 and :8443, tailnet :8099, 127.0.0.1:8099 | this repo |

- Each part runs under proot from the arm64 version of its image, unpacked into
  `~/.sonare-host/parts`.
- Nothing listens on the Wi-Fi.
- Funnel's gate passes on only requests that carry `X-Sonare-Key`.
- The dashboard on 127.0.0.1 needs the token in `~/.sonare-host/api-token`. On the tailnet, it
  accepts only your own Tailscale user.

## Android traps (why the code looks the way it does)

- **sonare-hostd is built with `GOOS=android`.** Go's linux build calls `faccessat2` (from
  `os/exec.LookPath`), and Android's app seccomp filter kills the process for it (SIGSYS).
- **Unpacking never calls chmod.** Go's `os.Root.Chmod` uses `fchmodat2`, which gets the same
  SIGSYS.
- **`hostd/build.sh` puts Tailscale's cert endpoint back.** Tailscale compiles that endpoint out of
  Android builds, and tsnet needs it to get Funnel's HTTPS certificate. Without it, Funnel answers
  every TLS handshake with "internal error".
- **Hard links become copies, and proot runs with `--link2symlink`.** Android refuses hard links.
- **There is no `/etc/resolv.conf`.** sonare-hostd sets its own DNS servers, and writes
  `resolv.conf` into each part's filesystem.
- **sonare-hostd pings its own Funnel address every 90 s.** Tailscale drops a Funnel relay's
  tunnel to the phone after a few idle minutes. On 2026-11-30, rebuilding it took minutes. The
  relays kept retrying the WireGuard handshake while the backend's requests timed out, so the admin
  page said "Piped down" while the phone said "Serving". The ping, through every relay address, keeps
  the tunnels in use. It also shows on the phone whether the internet can get in ("From the
  internet" on the dashboard, the second status line in the app). The phone's own checks can't
  show that, because they call Piped on 127.0.0.1.
- **Testing from `adb shell` doesn't show these.** It has neither the app's seccomp filter nor
  its SELinux domain. Test inside Termux, for example over `sshd` reached with
  `adb forward tcp:8022 tcp:8022`.
