# Sonare Host on Android 6 (proof of concept)

Download: `sonare-host-android6.apk` on the [v0.2.1 release](https://github.com/Rajan694/sonare-piped-host/releases/tag/v0.2.1)
(arm64 only). With no USB, serve it over Wi-Fi from a PC (`python3 -m http.server`) and open it in the phone's browser
with Settings → Security → Unknown sources on.

Current Termux and Termux:API need Android 7, so the normal app can't set up an Android 6 phone.
The Android 6 build works around that by carrying everything inside the APK:

- **Termux, apt-android-5 variant** (`termux-app_v0.118.0+f541bcd-apt-android-5-github-debug_arm64-v8a.apk`,
  from the termux-app GitHub Actions "Build" artifacts; they expire after 90 days). It uses the frozen
  `termux-main-21` package repo (proot 5.1.107, curl 7.67). It also enables the frozen game and
  science repos, whose signing key has expired, so install.sh disables those two before `pkg install`. Signed with the same GitHub debug key as
  the release builds, so Termux:Boot works with it.
- **Termux:Boot 0.8.1** (minSdk 21).
- **No Termux:API**: every GitHub release needs Android 7. sonare-hostd reads the battery from
  `/sys/class/power_supply/battery` instead, and install.sh skips the `termux-api` package below SDK 24.
- **The sonare-host kit** (install.sh, sonare-host, sonare-hostd, SHA256SUMS). The app serves it on
  `http://127.0.0.1:8097` and the install command sets `SONARE_HOST_BASE` to that, so nothing comes
  from a GitHub release.

sonare-hostd also points Go at Termux's CA bundle (`$PREFIX/etc/tls/cert.pem`): Android 6's own store has
no Let's Encrypt root, so the backend and the phone's own Funnel address would fail TLS checks.

## Build

```bash
cd hostd && ./build.sh android/arm64 -o ../dist/android6/assets/android6/kit -v 0.2.1-android6
```

Then put `termux.apk` and `termux-boot.apk` in `dist/android6/assets/android6/`, copy `termux/install.sh` and
`termux/sonare-host` into `kit/`, write `kit/SHA256SUMS` (sha256sum of the three kit files), and:

```bash
cd android && ./gradlew assembleRelease -Pandroid6Kit="$PWD/../dist/android6/assets"
```

Keep `assets/` holding only the kit: everything in it goes into the APK.

The pinned checksums of the two bundled APKs are in `Termux.ANDROID6`.

## Checked on an Android 6.0 emulator (x86_64, kernel 3.10)

Installing both bundled APKs, the RUN_COMMAND grant, the copied command fetching from the app's
kit server, `pkg install proot curl`, setup, Termux:Boot script, hostd running, battery from sysfs, and
TLS: Android 6's store rejects Let's Encrypt and Termux's bundle passes. The parts are arm64-only, so
Piped itself could not run there.

## Untested risks on a real Android 6 phone

- Old kernels (3.10/3.18): Bun officially wants 5.1+. Java and piped-proxy should be fine.
- proot 5.1.107 from 2020 with today's glibc rootfs images.
- The WebView dashboard uses `?.`/`??`, so Android System WebView needs to be Chrome 80+ (update it from Play).
- RAM: Piped's JVM gets `-Xmx1G`; a 3 GB phone is tight.
