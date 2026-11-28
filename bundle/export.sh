#!/usr/bin/env bash
# Builds the parts a phone downloads: arm64 root filesystems of the pinned images plus piped.jar,
# compressed with zstd, and a manifest.json listing each part's file, size and sha256.
#
#   bundle/export.sh [out-dir]                 default: bundle/out
#
#   PIPED_BACKEND=path   sonare-piped-backend checkout (default: ../sonare-piped-backend from the repo root)
#   PIPED_JAR=path       use this piped.jar instead of building one from PIPED_BACKEND
#   BUNDLE_VERSION=x     version string for the manifest (default: UTC date and time)
#
# Needs docker with buildx, zstd, python3. The exports use `docker buildx build -o type=tar`, so
# nothing is pulled into (or retagged in) the local image store.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
OUT="${1:-$HERE/out}"
PIPED_BACKEND="${PIPED_BACKEND:-$ROOT/../sonare-piped-backend}"
BUNDLE_VERSION="${BUNDLE_VERSION:-$(date -u +%Y.%m.%d-%H%M)}"
# Oldest sonare-hostd that understands this manifest's format.
MIN_HOSTD="0.1.0"

die() { echo "export.sh: $*" >&2; exit 1; }
command -v docker >/dev/null || die "docker is needed"
command -v zstd >/dev/null || die "zstd is needed"
command -v python3 >/dev/null || die "python3 is needed"
[ -f "$PIPED_BACKEND/docker-compose.yml" ] || die "no sonare-piped-backend at $PIPED_BACKEND (set PIPED_BACKEND)"

compose_pin() {
    grep -oE "$1@sha256:[0-9a-f]{64}" "$PIPED_BACKEND/docker-compose.yml" | head -1
}
lock_pin() {
    sed -n "s/^$1=//p" "$HERE/images.lock" | head -1
}

declare -A REFS=(
    [jre]="$(lock_pin jre)"
    [bg]="$(compose_pin 1337kavin/bg-helper-server)"
    [proxy]="$(compose_pin 1337kavin/piped-proxy)"
)
for part in jre bg proxy; do
    [ -n "${REFS[$part]}" ] || die "no pinned image for $part"
done

mkdir -p "$OUT"
rm -f "$OUT"/*.tar "$OUT"/*.tar.zst "$OUT"/piped.jar "$OUT"/manifest.json

for part in jre bg proxy; do
    echo "== $part: ${REFS[$part]} (linux/arm64)"
    printf 'FROM %s\n' "${REFS[$part]}" |
        docker buildx build --platform linux/arm64 -o "type=tar,dest=$OUT/$part.tar" - >/dev/null
    zstd -q -19 -T0 --rm "$OUT/$part.tar" -o "$OUT/$part.tar.zst"
done

if [ -n "${PIPED_JAR:-}" ]; then
    cp "$PIPED_JAR" "$OUT/piped.jar"
    PIPED_COMMIT="${PIPED_COMMIT:-unknown}"
else
    echo "== piped.jar from $PIPED_BACKEND"
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' EXIT
    docker buildx build --target build -o "type=local,dest=$tmp" "$PIPED_BACKEND" >/dev/null
    cp "$tmp/app/build/libs/piped-1.0-all.jar" "$OUT/piped.jar"
    PIPED_COMMIT="$(git -C "$PIPED_BACKEND" rev-parse HEAD 2>/dev/null || echo unknown)"
fi

echo "== manifest"
BUNDLE_VERSION="$BUNDLE_VERSION" MIN_HOSTD="$MIN_HOSTD" PIPED_COMMIT="$PIPED_COMMIT" \
REF_JRE="${REFS[jre]}" REF_BG="${REFS[bg]}" REF_PROXY="${REFS[proxy]}" \
python3 -I - "$OUT" <<'PY'
import hashlib, json, os, sys, datetime
out = sys.argv[1]
def part(name, file, source):
    path = os.path.join(out, file)
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return name, {"file": file, "size": os.path.getsize(path), "sha256": h.hexdigest(), "source": source}
parts = dict([
    part("jre", "jre.tar.zst", os.environ["REF_JRE"]),
    part("bg", "bg.tar.zst", os.environ["REF_BG"]),
    part("proxy", "proxy.tar.zst", os.environ["REF_PROXY"]),
    part("piped", "piped.jar", "sonare-piped-backend@" + os.environ["PIPED_COMMIT"]),
])
manifest = {
    "format": 1,
    "version": os.environ["BUNDLE_VERSION"],
    "created": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "minHostd": os.environ["MIN_HOSTD"],
    "parts": parts,
}
with open(os.path.join(out, "manifest.json"), "w") as f:
    json.dump(manifest, f, indent=2)
    f.write("\n")
for name, p in parts.items():
    print(f"{name:6} {p['size']/1e6:8.1f} MB  {p['sha256'][:16]}  {p['source']}")
PY
echo "Parts are in $OUT"
