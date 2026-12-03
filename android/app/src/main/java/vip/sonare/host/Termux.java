package vip.sonare.host;

import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.pm.Signature;
import android.os.Build;
import android.os.Bundle;

import java.security.MessageDigest;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;

/** Termux, its add-ons, and running commands inside it (RUN_COMMAND). */
final class Termux {
    static final String TERMUX = "com.termux";
    static final String BOOT = "com.termux.boot";
    static final String API = "com.termux.api";
    static final String RUN_COMMAND_PERMISSION = "com.termux.permission.RUN_COMMAND";
    static final String PREFIX = "/data/data/com.termux/files/usr";
    static final String HOME = "/data/data/com.termux/files/home";

    /** One app we can install for the user: pinned GitHub build (or a bundled asset) and its checksum. */
    static final class App {
        final String pkg, label, url, sha256, asset;

        App(String pkg, String label, String url, String sha256) {
            this(pkg, label, url, sha256, null);
        }

        App(String pkg, String label, String url, String sha256, String asset) {
            this.pkg = pkg;
            this.label = label;
            this.url = url;
            this.sha256 = sha256;
            this.asset = asset;
        }
    }

    /** Android 6 (and 5) can't run the current Termux, which needs Android 7. */
    static final boolean OLD_ANDROID = Build.VERSION.SDK_INT < 24;

    /** The apps this phone gets: {@link #MODERN} on Android 7+, {@link #ANDROID6} below. */
    static App[] apps() {
        return OLD_ANDROID ? ANDROID6 : MODERN;
    }

    // All three from the termux/* GitHub releases. They must share a signing key (the add-ons only
    // talk to a Termux signed like them), so F-Droid and GitHub builds can't be mixed.
    static final App[] MODERN = {
        new App(TERMUX, "Termux",
            "https://github.com/termux/termux-app/releases/download/v0.118.3/termux-app_v0.118.3%2Bgithub-debug_arm64-v8a.apk",
            "72fdb596045116bf5ba1b5bdf5b26fddb9acc0bd074ad9f2da9eb0ae85e83a4e"),
        new App(BOOT, "Termux:Boot",
            "https://github.com/termux/termux-boot/releases/download/v0.8.1/termux-boot-app_v0.8.1%2Bgithub.debug.apk",
            "97e6d336f05b59f7cb25e8efa7173e0a6e665f3022b75c6d55a69b6399ecacc8"),
        new App(API, "Termux:API",
            "https://github.com/termux/termux-api/releases/download/v0.53.0/termux-api-app_v0.53.0%2Bgithub.debug.apk",
            "ecf916ff80ae751e65c092f51c055cce4de417ebeea8e449cd0f294afdbde39a"),
    };

    // Android 6: Termux's apt-android-5 variant (packages from the frozen termux-main-21 repo) and
    // Termux:Boot, both bundled as assets by an Android 6 build (-Pandroid6Kit=dir, see
    // docs/ANDROID6.md). They're signed with the same GitHub debug key as MODERN. Every Termux:API
    // release needs Android 7, so there's none; sonare-hostd reads the battery from sysfs instead.
    static final App[] ANDROID6 = {
        new App(TERMUX, "Termux (Android 5/6 build)", null,
            "aded4856355dc94686ceac3e8b67c97088950c88406897cf0631249d72eecb26", "android6/termux.apk"),
        new App(BOOT, "Termux:Boot", null,
            "97e6d336f05b59f7cb25e8efa7173e0a6e665f3022b75c6d55a69b6399ecacc8", "android6/termux-boot.apk"),
    };

    /** SHA-256 of the signing certificate of the GitHub builds above. */
    static final String GITHUB_SIGNER = "b6da01480eefd5fbf2cd3771b8d1021ec791304bdd6c4bf41d3faabad48ee5e1";

    private Termux() {}

    static boolean installed(Context ctx, String pkg) {
        try {
            ctx.getPackageManager().getPackageInfo(pkg, 0);
            return true;
        } catch (PackageManager.NameNotFoundException e) {
            return false;
        }
    }

    /** SHA-256 of an installed app's signing certificate, or null. */
    @SuppressWarnings("deprecation")
    static String signer(Context ctx, String pkg) {
        try {
            PackageManager pm = ctx.getPackageManager();
            Signature[] sigs;
            if (Build.VERSION.SDK_INT >= 28) {
                PackageInfo pi = pm.getPackageInfo(pkg, PackageManager.GET_SIGNING_CERTIFICATES);
                sigs = pi.signingInfo == null ? null : pi.signingInfo.getApkContentsSigners();
            } else {
                sigs = pm.getPackageInfo(pkg, PackageManager.GET_SIGNATURES).signatures;
            }
            if (sigs == null || sigs.length == 0) return null;
            return Util.hex(MessageDigest.getInstance("SHA-256").digest(sigs[0].toByteArray()));
        } catch (Exception e) {
            return null;
        }
    }

    /** What a finished command printed. exitCode is null if Termux couldn't run it at all. */
    static final class Result {
        final String stdout, stderr, error;
        final Integer exitCode;

        Result(String stdout, String stderr, Integer exitCode, String error) {
            this.stdout = stdout == null ? "" : stdout;
            this.stderr = stderr == null ? "" : stderr;
            this.exitCode = exitCode;
            this.error = error;
        }

        boolean ok() {
            return exitCode != null && exitCode == 0;
        }

        @Override
        public String toString() {
            if (error != null && !error.isEmpty()) return error;
            String s = stderr.trim().isEmpty() ? stdout.trim() : stderr.trim();
            return "exit " + exitCode + (s.isEmpty() ? "" : ": " + s);
        }
    }

    interface Callback {
        void done(Result r);
    }

    private static final AtomicInteger nextId = new AtomicInteger(1000);
    private static final Map<Integer, Callback> waiting = new HashMap<>();

    /**
     * Runs PREFIX/bin/{program} args... in the background inside Termux and calls back on the main
     * thread with its output. Needs the RUN_COMMAND permission and allow-external-apps=true in
     * ~/.termux/termux.properties (install.sh sets it). Throws if Termux refuses to start it.
     */
    static void run(Context ctx, String program, String[] args, Callback cb) {
        int id = nextId.incrementAndGet();
        synchronized (waiting) {
            waiting.put(id, cb);
        }
        Intent result = new Intent(ctx, CommandResultReceiver.class).putExtra("id", id);
        int flags = PendingIntent.FLAG_ONE_SHOT | (Build.VERSION.SDK_INT >= 31 ? PendingIntent.FLAG_MUTABLE : 0);
        PendingIntent pi = PendingIntent.getBroadcast(ctx, id, result, flags);

        Intent intent = new Intent("com.termux.RUN_COMMAND")
            .setClassName(TERMUX, "com.termux.app.RunCommandService")
            .putExtra("com.termux.RUN_COMMAND_PATH", PREFIX + "/bin/" + program)
            .putExtra("com.termux.RUN_COMMAND_ARGUMENTS", args)
            .putExtra("com.termux.RUN_COMMAND_WORKDIR", HOME)
            .putExtra("com.termux.RUN_COMMAND_BACKGROUND", true)
            .putExtra("com.termux.RUN_COMMAND_PENDING_INTENT", pi);
        try {
            ctx.startService(intent);
        } catch (RuntimeException e) {
            synchronized (waiting) {
                waiting.remove(id);
            }
            throw e;
        }
    }

    /** Called by CommandResultReceiver with Termux's result bundle. */
    static void deliver(int id, Bundle b) {
        Callback cb;
        synchronized (waiting) {
            cb = waiting.remove(id);
        }
        if (cb == null) return;
        Result r;
        if (b == null) {
            r = new Result("", "", null, "Termux sent no result");
        } else {
            Integer code = b.containsKey("exitCode") ? b.getInt("exitCode") : null;
            String err = b.getString("errmsg");
            if (b.getInt("err", -1) > 0 && (err == null || err.isEmpty())) err = "Termux error " + b.getInt("err");
            if (b.getInt("err", -1) <= 0) err = null;
            r = new Result(b.getString("stdout"), b.getString("stderr"), code, err);
        }
        cb.done(r);
    }

    /** The command a user pastes into Termux once. */
    static String installCommand(String phoneName) {
        String name = phoneName.replaceAll("['\"\\\\$`]", "").trim();
        if (OLD_ANDROID) {
            // install.sh, sonare-host and sonare-hostd come from this app (KitServer), not GitHub.
            String base = KitServer.BASE;
            return "curl -fsSL " + base + "/install.sh | SONARE_HOST_BASE=" + base
                + " SONARE_NONINTERACTIVE=1 SONARE_HOST_NAME='" + name + "' bash";
        }
        return "curl -fsSL https://github.com/Rajan694/sonare-piped-host/releases/latest/download/install.sh"
            + " | SONARE_NONINTERACTIVE=1 SONARE_HOST_NAME='" + name + "' bash";
    }
}
