#!/data/data/com.termux/files/usr/bin/bash
# Installs sonare-hostd in Termux and sets this phone up to host Sonare's Piped backend.
#
#   curl -fsSL https://github.com/Rajan694/sonare-piped-host/releases/latest/download/install.sh | bash
#
# Safe to run again: it updates sonare-hostd and keeps the existing setup.
#
#   SONARE_HOST_BASE=url   where to download from (default: the latest GitHub release)
#   SONARE_HOST_NAME=name  name for this phone (default: the phone model)
#   SONARE_PIPED_KEY=hex   the PIPED_KEY (default: ask; or enter it later in the dashboard)
#   SONARE_NONINTERACTIVE=1  ask nothing (the Sonare Host app's command sets this)
set -euo pipefail

BASE="${SONARE_HOST_BASE:-https://github.com/Rajan694/sonare-piped-host/releases/latest/download}"
HOME_DIR="${SONARE_HOST_HOME:-$HOME/.sonare-host}"

say() { printf '\n== %s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }

[ -n "${PREFIX:-}" ] && [ -d "$PREFIX/bin" ] || die "run this inside Termux (from F-Droid or GitHub, not the Play Store)"
case "$(uname -m)" in
    aarch64) ARCH=android-arm64 ;;
    *) die "this phone is $(uname -m); sonare-host needs a 64-bit ARM phone" ;;
esac

# Termux:API needs Android 7, so Android 6 goes without it (sonare-hostd reads the battery from
# sysfs then). Without the app, termux-api's commands just hang.
PACKAGES="proot termux-api curl"
SDK="$(getprop ro.build.version.sdk 2>/dev/null || true)"
case "$SDK" in ''|*[!0-9]*) SDK=99 ;; esac
if [ "$SDK" -lt 24 ]; then
    PACKAGES="proot curl"
    # The Android 5/6 Termux ships the frozen game/science repos too; their signing key has
    # expired, which fails `apt update` and with it every install. Only the main repo is needed.
    for l in game science; do
        f="$PREFIX/etc/apt/sources.list.d/$l.list"
        if [ -f "$f" ]; then mv -f "$f" "$f.disabled"; fi
    done
fi
say "Packages: $PACKAGES"
# shellcheck disable=SC2086
pkg install -y $PACKAGES >/dev/null

fetch() { # fetch NAME DEST: download a release file and check it against SHA256SUMS
    curl -fsSL --retry 3 -o "$2.tmp" "$BASE/$1"
    want="$(grep " $1\$" "$SUMS" | cut -d' ' -f1)"
    got="$(sha256sum "$2.tmp" | cut -d' ' -f1)"
    [ -n "$want" ] && [ "$want" = "$got" ] || { rm -f "$2.tmp"; die "checksum mismatch for $1"; }
    mv -f "$2.tmp" "$2"
}

say "Downloading sonare-hostd"
SUMS="$(mktemp)"
trap 'rm -f "$SUMS"' EXIT
curl -fsSL --retry 3 -o "$SUMS" "$BASE/SHA256SUMS"
fetch "sonare-hostd-$ARCH" "$PREFIX/bin/sonare-hostd"
fetch "sonare-host" "$PREFIX/bin/sonare-host"
chmod 755 "$PREFIX/bin/sonare-hostd" "$PREFIX/bin/sonare-host"
sonare-hostd version

if [ ! -f "$HOME_DIR/host.json" ]; then
    say "Setting up this phone"
    model="$(getprop ro.product.marketname 2>/dev/null || true)"
    [ -n "$model" ] || model="$(getprop ro.product.model 2>/dev/null || echo phone)"
    name="${SONARE_HOST_NAME:-}"
    if [ -z "$name" ] && [ "${SONARE_NONINTERACTIVE:-}" = 1 ]; then
        name="$model"
    elif [ -z "$name" ]; then
        printf 'Name for this phone [%s]: ' "$model" >/dev/tty
        read -r name </dev/tty || true
        name="${name:-$model}"
    fi
    key="${SONARE_PIPED_KEY:-}"
    if [ -z "$key" ] && [ "${SONARE_NONINTERACTIVE:-}" != 1 ]; then
        echo "Paste PIPED_KEY from sonare-piped-backend/.env on the PC (leave empty to add it later):" >/dev/tty
        read -rs key </dev/tty || true
        echo >/dev/tty
    fi
    # The key goes in on stdin, so it never shows up in the process list.
    printf '%s' "$key" | sonare-hostd setup --name "$name" --key -
else
    echo "Already set up ($HOME_DIR/host.json); keeping it."
fi

say "Let the Sonare Host app run sonare-host commands"
mkdir -p "$HOME/.termux"
PROPS="$HOME/.termux/termux.properties"
if ! grep -qE '^\s*allow-external-apps\s*=\s*true' "$PROPS" 2>/dev/null; then
    printf '\n# Lets the Sonare Host app start and stop sonare-hostd (RUN_COMMAND).\nallow-external-apps = true\n' >>"$PROPS"
fi
command -v termux-reload-settings >/dev/null && termux-reload-settings || true

say "Start on boot (Termux:Boot)"
mkdir -p "$HOME/.termux/boot"
cat >"$HOME/.termux/boot/sonare-host" <<'EOF'
#!/data/data/com.termux/files/usr/bin/sh
# Started by Termux:Boot after the phone boots.
termux-wake-lock
sonare-host start
EOF
chmod 755 "$HOME/.termux/boot/sonare-host"

say "Starting sonare-hostd"
sonare-host restart

cat <<'EOF'

Next:
  0. Using the Sonare Host app? Go back to it now; it does the rest.
  1. sonare-host status       shows a Tailscale sign-in link the first time; open it and approve.
  2. sonare-host open         the dashboard; press Connect (first time downloads ~310 MB of parts).
  3. Once, in Android settings: Termux, Termux:Boot -> Battery -> Unrestricted / no optimisation,
     and on realme/OPPO also allow Auto-launch. Open the Termux:Boot app once so it can run at boot.
  4. Wi-Fi -> advanced: keep Wi-Fi on during sleep.
EOF
