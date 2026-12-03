package vip.sonare.host;

import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInstaller;
import android.os.Build;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.security.MessageDigest;

/** Downloads a pinned APK, checks its SHA-256, and hands it to Android's installer. */
final class Installer {
    interface Progress {
        void update(String message);
    }

    private Installer() {}

    /** Runs on a background thread. Android then shows its own "Install?" screen. */
    static void install(Context ctx, Termux.App app, Progress progress) throws Exception {
        File apk = new File(ctx.getCacheDir(), app.pkg + ".apk");
        if (!apk.exists() || !app.sha256.equals(sha256(apk))) {
            if (app.asset != null) copyAsset(ctx, app, apk, progress);
            else download(app, apk, progress);
        }
        progress.update("Opening the installer for " + app.label + "…");
        PackageInstaller pi = ctx.getPackageManager().getPackageInstaller();
        PackageInstaller.SessionParams params =
            new PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL);
        params.setAppPackageName(app.pkg);
        int session = pi.createSession(params);
        try (PackageInstaller.Session s = pi.openSession(session)) {
            try (OutputStream out = s.openWrite("base.apk", 0, apk.length());
                 InputStream in = new FileInputStream(apk)) {
                byte[] buf = new byte[1 << 16];
                int n;
                while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                s.fsync(out);
            }
            Intent done = new Intent(ctx, InstallResultReceiver.class).putExtra("label", app.label);
            int flags = PendingIntent.FLAG_UPDATE_CURRENT | (Build.VERSION.SDK_INT >= 31 ? PendingIntent.FLAG_MUTABLE : 0);
            PendingIntent p = PendingIntent.getBroadcast(ctx, session, done, flags);
            s.commit(p.getIntentSender());
        }
    }

    private static void download(Termux.App app, File dest, Progress progress) throws Exception {
        File tmp = new File(dest.getPath() + ".part");
        HttpURLConnection c = (HttpURLConnection) new URL(app.url).openConnection();
        c.setConnectTimeout(20000);
        c.setReadTimeout(60000);
        c.setInstanceFollowRedirects(true);
        int code = c.getResponseCode();
        if (code != 200) throw new Exception(app.label + ": download answered HTTP " + code);
        long total = c.getContentLength(); // getContentLengthLong needs Android 7
        MessageDigest md = MessageDigest.getInstance("SHA-256");
        long done = 0, lastShown = 0;
        try (InputStream in = c.getInputStream(); OutputStream out = new FileOutputStream(tmp)) {
            byte[] buf = new byte[1 << 16];
            int n;
            while ((n = in.read(buf)) > 0) {
                out.write(buf, 0, n);
                md.update(buf, 0, n);
                done += n;
                if (done - lastShown > 512 * 1024) {
                    lastShown = done;
                    progress.update("Downloading " + app.label + ": " + Util.mb(done)
                        + (total > 0 ? " of " + Util.mb(total) : ""));
                }
            }
        } finally {
            c.disconnect();
        }
        String got = Util.hex(md.digest());
        if (!got.equals(app.sha256)) {
            tmp.delete();
            throw new Exception(app.label + ": checksum mismatch, not installing it");
        }
        if (!tmp.renameTo(dest)) throw new Exception("couldn't save " + dest);
    }

    /** Android 6 builds carry their Termux apps as assets (see Termux.ANDROID6). */
    private static void copyAsset(Context ctx, Termux.App app, File dest, Progress progress) throws Exception {
        progress.update("Unpacking " + app.label + "…");
        File tmp = new File(dest.getPath() + ".part");
        try (InputStream in = ctx.getAssets().open(app.asset); OutputStream out = new FileOutputStream(tmp)) {
            byte[] buf = new byte[1 << 16];
            int n;
            while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
        } catch (java.io.FileNotFoundException e) {
            throw new Exception("This build doesn't include " + app.label + "; use the Android 6 build of Sonare Host");
        }
        if (!app.sha256.equals(sha256(tmp))) {
            tmp.delete();
            throw new Exception(app.label + ": bundled copy doesn't match its checksum");
        }
        if (!tmp.renameTo(dest)) throw new Exception("couldn't save " + dest);
    }

    private static String sha256(File f) {
        try (InputStream in = new FileInputStream(f)) {
            MessageDigest md = MessageDigest.getInstance("SHA-256");
            byte[] buf = new byte[1 << 16];
            int n;
            while ((n = in.read(buf)) > 0) md.update(buf, 0, n);
            return Util.hex(md.digest());
        } catch (Exception e) {
            return "";
        }
    }
}
