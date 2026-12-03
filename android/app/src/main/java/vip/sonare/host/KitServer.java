package vip.sonare.host;

import android.content.Context;
import android.content.res.AssetManager;
import android.util.Log;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;
import java.util.List;

/**
 * Android 6 only: serves the bundled sonare-host kit (install.sh, sonare-host, sonare-hostd and
 * their SHA256SUMS) on 127.0.0.1 so Termux can install from this app instead of GitHub. The
 * install command points SONARE_HOST_BASE here. Runs while the app's process lives.
 */
final class KitServer {
    static final int PORT = 8097;
    static final String BASE = "http://127.0.0.1:" + PORT;
    private static final String DIR = "android6/kit/";
    private static final List<String> FILES =
        Arrays.asList("install.sh", "sonare-host", "sonare-hostd-android-arm64", "SHA256SUMS");

    private static boolean started;

    private KitServer() {}

    /** True if this build carries the kit (an Android 6 build). */
    static boolean bundled(Context ctx) {
        try (InputStream in = ctx.getAssets().open(DIR + "SHA256SUMS")) {
            return true;
        } catch (IOException e) {
            return false;
        }
    }

    static synchronized void start(Context ctx) {
        if (started) return;
        AssetManager assets = ctx.getApplicationContext().getAssets();
        ServerSocket server;
        try {
            server = new ServerSocket(PORT, 8, InetAddress.getByName("127.0.0.1"));
        } catch (IOException e) {
            Log.w("KitServer", "can't listen on " + PORT, e);
            return;
        }
        started = true;
        Thread t = new Thread(() -> {
            while (true) {
                try {
                    Socket s = server.accept();
                    Util.IO.execute(() -> serve(assets, s));
                } catch (IOException e) {
                    Log.w("KitServer", "accept", e);
                }
            }
        }, "kit-server");
        t.setDaemon(true);
        t.start();
    }

    private static void serve(AssetManager assets, Socket s) {
        try (Socket sock = s) {
            sock.setSoTimeout(30000);
            BufferedReader r = new BufferedReader(new InputStreamReader(sock.getInputStream(), StandardCharsets.ISO_8859_1));
            String line = r.readLine();
            if (line == null) return;
            String[] req = line.split(" ");
            while ((line = r.readLine()) != null && !line.isEmpty()) {
                // headers: ignored
            }
            OutputStream out = sock.getOutputStream();
            String name = req.length >= 2 && req[1].startsWith("/") ? req[1].substring(1) : "";
            boolean head = "HEAD".equals(req[0]);
            if (!("GET".equals(req[0]) || head) || !FILES.contains(name)) {
                out.write("HTTP/1.0 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n".getBytes(StandardCharsets.ISO_8859_1));
                return;
            }
            try (InputStream in = assets.open(DIR + name)) {
                // Assets may be compressed, so the length isn't known up front: HTTP/1.0, close to end.
                out.write("HTTP/1.0 200 OK\r\nContent-Type: application/octet-stream\r\nConnection: close\r\n\r\n".getBytes(StandardCharsets.ISO_8859_1));
                if (!head) {
                    byte[] buf = new byte[1 << 16];
                    int n;
                    while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                }
            }
            out.flush();
        } catch (IOException e) {
            Log.w("KitServer", "serve", e);
        }
    }
}
