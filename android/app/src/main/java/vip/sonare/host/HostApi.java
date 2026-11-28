package vip.sonare.host;

import org.json.JSONObject;

import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;

/** sonare-hostd's local API on 127.0.0.1:8099, with the token from `sonare-hostd url`. */
final class HostApi {
    static final String BASE = "http://127.0.0.1:8099";

    private HostApi() {}

    /** Blocking; call off the main thread. Throws IOException if sonare-hostd isn't running. */
    static JSONObject call(String token, String method, String path) throws IOException {
        HttpURLConnection c = (HttpURLConnection) new URL(BASE + path).openConnection();
        c.setConnectTimeout(2000);
        c.setReadTimeout(15000);
        c.setRequestMethod(method);
        c.setRequestProperty("Authorization", "Bearer " + token);
        if ("POST".equals(method)) {
            c.setDoOutput(true);
            try (OutputStream out = c.getOutputStream()) {
                out.write(new byte[0]);
            }
        }
        try {
            int code = c.getResponseCode();
            InputStream in = code < 400 ? c.getInputStream() : c.getErrorStream();
            String body = in == null ? "" : Util.readAll(in, 1 << 20);
            if (code == 401) throw new IOException("token refused");
            try {
                return new JSONObject(body);
            } catch (Exception e) {
                throw new IOException("HTTP " + code + ": " + body);
            }
        } finally {
            c.disconnect();
        }
    }

    /** Pulls the token out of `sonare-hostd url` output: http://127.0.0.1:8099/?token=<hex> */
    static String tokenFrom(String urlLine) {
        int i = urlLine.indexOf("token=");
        if (i < 0) return null;
        String t = urlLine.substring(i + 6).trim();
        return t.matches("[0-9a-f]{32,128}") ? t : null;
    }
}
