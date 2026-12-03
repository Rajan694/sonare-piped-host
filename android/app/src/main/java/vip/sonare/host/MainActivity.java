package vip.sonare.host;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.graphics.Typeface;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.provider.Settings;
import android.text.InputType;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.Arrays;

/**
 * Sonare Host: sets a phone up to host Sonare's Piped backend through Termux, then shows
 * sonare-hostd's dashboard with Connect / Disconnect.
 */
public class MainActivity extends Activity {
    private static MainActivity open;

    private SharedPreferences prefs;
    private LinearLayout root, setupList, dashBar;
    private TextView statusLine, statusDetail;
    private Button connectBtn, disconnectBtn, startBtn;
    private WebView web;
    private boolean showSetup;
    private boolean webLoaded;

    // What refresh() found.
    private String hostdVersion;   // null until `sonare-hostd version` worked
    private String hostdError;     // why it didn't
    private boolean checkingHostd;
    private String installing;     // label of the app being installed, if any
    private String installMsg;

    static void refreshIfOpen() {
        if (open != null) open.refresh();
    }

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        prefs = getSharedPreferences("host", MODE_PRIVATE);
        root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        setContentView(root);
        if (!Arrays.asList(Build.SUPPORTED_ABIS).contains("arm64-v8a")) {
            TextView t = text("This phone isn't 64-bit ARM, so it can't host Sonare's Piped backend.", 16, false);
            t.setPadding(dp(24), dp(48), dp(24), dp(24));
            root.addView(t);
            return;
        }
        if (Termux.OLD_ANDROID && KitServer.bundled(this)) KitServer.start(this);
        buildDashboardBar();
        ScrollView scroll = new ScrollView(this);
        setupList = new LinearLayout(this);
        setupList.setOrientation(LinearLayout.VERTICAL);
        setupList.setPadding(dp(16), dp(8), dp(16), dp(24));
        scroll.addView(setupList);
        root.addView(scroll, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1));
        web = new WebView(this);
        root.addView(web, new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, 0, 1));
        setUpWebView();
    }

    @Override
    protected void onResume() {
        super.onResume();
        open = this;
        refresh();
        poll();
    }

    @Override
    protected void onPause() {
        super.onPause();
        open = null;
        Util.MAIN.removeCallbacks(pollTask);
    }

    // ---- State

    private boolean has(String pkg) {
        return Termux.installed(this, pkg);
    }

    private boolean permitted() {
        return has(Termux.TERMUX) && checkSelfPermission(Termux.RUN_COMMAND_PERMISSION) == PackageManager.PERMISSION_GRANTED;
    }

    private String token() {
        return prefs.getString("token", null);
    }

    private boolean ready() {
        for (Termux.App app : Termux.apps()) {
            if (!has(app.pkg)) return false;
        }
        return permitted() && hostdVersion != null && token() != null;
    }

    /** Re-reads everything and redraws. Asks Termux about sonare-hostd when it can. */
    void refresh() {
        if (setupList == null) return;
        if (permitted() && hostdVersion == null && !checkingHostd) checkHostd();
        render();
    }

    private void checkHostd() {
        checkingHostd = true;
        try {
            Termux.run(this, "sonare-hostd", new String[] {"version"}, r -> {
                checkingHostd = false;
                if (r.ok()) {
                    hostdVersion = r.stdout.trim();
                    hostdError = null;
                    if (token() == null) fetchToken();
                } else {
                    hostdError = describe(r);
                }
                render();
            });
        } catch (RuntimeException e) {
            checkingHostd = false;
            hostdError = "Termux refused: " + e.getMessage();
        }
    }

    private void fetchToken() {
        Termux.run(this, "sonare-hostd", new String[] {"url"}, r -> {
            String t = r.ok() ? HostApi.tokenFrom(r.stdout) : null;
            if (t != null) prefs.edit().putString("token", t).apply();
            else hostdError = "Couldn't read sonare-hostd's token: " + describe(r);
            render();
        });
    }

    private static String describe(Termux.Result r) {
        String s = r.toString();
        if (s.contains("allow-external-apps")) {
            return "Termux doesn't accept commands from apps yet: run the setup command in Termux (the 'Install sonare-host in Termux' step).";
        }
        if (s.contains("No such file") || (r.exitCode != null && r.exitCode == 127)) {
            return "sonare-host isn't installed in Termux yet.";
        }
        return s;
    }

    // ---- Drawing

    private void render() {
        boolean dash = ready() && !showSetup;
        dashBar.setVisibility(ready() ? View.VISIBLE : View.GONE);
        ((View) setupList.getParent()).setVisibility(dash ? View.GONE : View.VISIBLE);
        web.setVisibility(dash ? View.VISIBLE : View.GONE);
        if (dash && !webLoaded) {
            webLoaded = true;
            web.loadUrl(HostApi.BASE + "/?token=" + token());
        }
        if (!dash) renderSetup();
    }

    private void renderSetup() {
        setupList.removeAllViews();
        TextView title = text("Sonare Host", 24, true);
        title.setPadding(0, dp(16), 0, dp(4));
        setupList.addView(title);
        setupList.addView(text("Hosts Sonare's Piped backend on this phone. Finish these steps once.", 14, false));
        if (Termux.OLD_ANDROID) {
            setupList.addView(text(KitServer.bundled(this)
                ? "\nAndroid " + Build.VERSION.RELEASE + ": this is the Android 6 test build. It installs an older Termux and has no Termux:API (battery comes from the kernel instead). Keep this app open in the background during step 4."
                : "\nAndroid " + Build.VERSION.RELEASE + " needs the Android 6 build of Sonare Host; this one can't set it up.", 13, false));
        }

        // Name
        LinearLayout nameCard = card("This phone's name", "It becomes its address: sonare-host-<name>. Set it before step 5.");
        EditText name = new EditText(this);
        name.setText(prefs.getString("name", Build.MANUFACTURER + " " + Build.MODEL));
        name.setInputType(InputType.TYPE_CLASS_TEXT);
        name.setOnFocusChangeListener((v, focus) -> {
            if (!focus) prefs.edit().putString("name", name.getText().toString().trim()).apply();
        });
        nameCard.addView(name);
        setupList.addView(nameCard);

        // 1-3: the Termux apps
        String termuxSigner = has(Termux.TERMUX) ? Termux.signer(this, Termux.TERMUX) : null;
        boolean otherTermux = termuxSigner != null && !Termux.GITHUB_SIGNER.equals(termuxSigner);
        int step = 1;
        for (Termux.App app : Termux.apps()) {
            boolean done = has(app.pkg);
            LinearLayout c = card(step++ + ". Install " + app.label, done ? "✓ Installed" : installing != null && installing.equals(app.label) ? installMsg : app.asset != null ? "Bundled with this app, checked against a pinned checksum." : "From its GitHub release, checked against a pinned checksum.");
            if (!done) {
                if (otherTermux && !app.pkg.equals(Termux.TERMUX)) {
                    c.addView(text("Your Termux isn't the GitHub build. Install " + app.label + " from the same place you got Termux (F-Droid), or they won't work together.", 13, false));
                } else {
                    Button b = button(installing != null ? "Installing…" : "Install");
                    b.setEnabled(installing == null);
                    b.setOnClickListener(v -> install(app));
                    c.addView(b);
                }
            }
            setupList.addView(c);
        }

        // 4: permission
        LinearLayout perm = card(step++ + ". Let Sonare Host control Termux",
            permitted() ? "✓ Allowed" : "So it can start and stop sonare-hostd for you.");
        if (!permitted()) {
            Button b = button("Allow");
            b.setEnabled(has(Termux.TERMUX));
            b.setOnClickListener(v -> requestPermissions(new String[] {Termux.RUN_COMMAND_PERMISSION}, 1));
            perm.addView(b);
        }
        setupList.addView(perm);

        // 5: install sonare-host inside Termux
        String hostDetail;
        if (hostdVersion != null) hostDetail = "✓ sonare-hostd " + hostdVersion + (token() == null ? " (getting its access token…)" : "");
        else if (checkingHostd) hostDetail = "Checking…";
        else hostDetail = "Copy the command, then in Termux long-press → Paste and press Enter. The first time, Termux sets itself up for a moment before its $ prompt appears."
            + (hostdError != null && permitted() ? "\n\nLast check: " + hostdError : "");
        LinearLayout inst = card(step++ + ". Install sonare-host in Termux", hostDetail);
        if (hostdVersion == null) {
            LinearLayout row = row();
            Button copy = button("Copy command & open Termux");
            copy.setEnabled(has(Termux.TERMUX));
            copy.setOnClickListener(v -> {
                String n = name.getText().toString().trim();
                prefs.edit().putString("name", n).apply();
                ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
                cm.setPrimaryClip(ClipData.newPlainText("sonare-host setup", Termux.installCommand(n)));
                Toast.makeText(this, "Copied. Paste it in Termux and press Enter.", Toast.LENGTH_LONG).show();
                launch(Termux.TERMUX);
            });
            row.addView(copy);
            Button again = button("Check again");
            again.setEnabled(permitted());
            again.setOnClickListener(v -> refresh());
            row.addView(again);
            inst.addView(row);
        }
        setupList.addView(inst);

        // 6: keep it running
        boolean kept = prefs.getBoolean("keepAlive", false);
        LinearLayout keep = card(step + ". Keep it running",
            "Android stops background apps to save battery. Set Termux and Termux:Boot to Unrestricted"
                + " (or \"Don't optimise\"); on realme, OPPO, Xiaomi and vivo also allow Auto-launch. Open"
                + " Termux:Boot once so it can start hosting after a reboot. Also turn on \"keep Wi-Fi on during sleep\".");
        LinearLayout r1 = row();
        Button tb = button("Termux settings");
        tb.setOnClickListener(v -> appSettings(Termux.TERMUX));
        r1.addView(tb);
        Button bb = button("Termux:Boot settings");
        bb.setEnabled(has(Termux.BOOT));
        bb.setOnClickListener(v -> appSettings(Termux.BOOT));
        r1.addView(bb);
        keep.addView(r1);
        Button ob = button("Open Termux:Boot once");
        ob.setEnabled(has(Termux.BOOT));
        ob.setOnClickListener(v -> launch(Termux.BOOT));
        keep.addView(ob);
        CheckBox done = new CheckBox(this);
        done.setText("I've done this");
        done.setChecked(kept);
        done.setOnCheckedChangeListener((v, on) -> prefs.edit().putBoolean("keepAlive", on).apply());
        keep.addView(done);
        setupList.addView(keep);

        if (ready()) {
            Button go = button("Open the dashboard");
            go.setOnClickListener(v -> {
                showSetup = false;
                render();
            });
            setupList.addView(go);
        }
    }

    // ---- Dashboard bar: status, Connect / Disconnect, Setup

    private void buildDashboardBar() {
        dashBar = new LinearLayout(this);
        dashBar.setOrientation(LinearLayout.VERTICAL);
        dashBar.setPadding(dp(16), dp(12), dp(16), dp(8));
        statusLine = text("…", 17, true);
        statusDetail = text("", 13, false);
        dashBar.addView(statusLine);
        dashBar.addView(statusDetail);
        LinearLayout buttons = row();
        connectBtn = button("Connect");
        connectBtn.setOnClickListener(v -> action("/api/connect"));
        disconnectBtn = button("Disconnect");
        disconnectBtn.setOnClickListener(v -> new AlertDialog.Builder(this)
            .setMessage("Stop serving Piped from this phone?")
            .setPositiveButton("Disconnect", (d, w) -> action("/api/disconnect"))
            .setNegativeButton("Cancel", null).show());
        startBtn = button("Start sonare-hostd");
        startBtn.setOnClickListener(v -> startHostd());
        Button setup = button("Setup");
        setup.setOnClickListener(v -> {
            showSetup = !showSetup;
            render();
        });
        buttons.addView(connectBtn);
        buttons.addView(disconnectBtn);
        buttons.addView(startBtn);
        buttons.addView(setup);
        dashBar.addView(buttons);
        dashBar.setVisibility(View.GONE);
        root.addView(dashBar);
    }

    private final Runnable pollTask = this::poll;

    /** Every 3 s while visible: sonare-hostd's status for the bar. */
    private void poll() {
        Util.MAIN.removeCallbacks(pollTask);
        String t = token();
        if (t != null) {
            Util.IO.execute(() -> {
                JSONObject s;
                String err = null;
                try {
                    s = HostApi.call(t, "GET", "/api/status");
                } catch (Exception e) {
                    s = null;
                    err = e.getMessage();
                }
                JSONObject status = s;
                String error = err;
                Util.MAIN.post(() -> showStatus(status, error));
            });
        }
        Util.MAIN.postDelayed(pollTask, 3000);
    }

    private void showStatus(JSONObject s, String error) {
        if (s == null) {
            boolean refused = error != null && error.contains("token refused");
            statusLine.setText(refused ? "sonare-hostd changed its token" : "sonare-hostd isn't running");
            statusDetail.setText(refused ? "Open Setup and check again." : "Start it here, or run `sonare-host start` in Termux.");
            if (refused) prefs.edit().remove("token").apply();
            connectBtn.setVisibility(View.GONE);
            disconnectBtn.setVisibility(View.GONE);
            startBtn.setVisibility(View.VISIBLE);
            return;
        }
        startBtn.setVisibility(View.GONE);
        boolean serving = s.optBoolean("serving");
        String phase = s.optString("phase");
        JSONObject host = s.optJSONObject("host");
        JSONObject ts = s.optJSONObject("tailscale");
        String name = host == null ? "" : host.optString("name");
        // The parts and checks run on this phone; reach is the phone trying its own address from
        // the internet, the way the Sonare server gets in. Without it, "Serving" here and
        // "Piped down" on the admin page could both be true at once.
        JSONObject reach = s.optJSONObject("reach");
        boolean unreachable = reach != null && reachedRelays(reach) == 0;
        if (serving && unreachable) statusLine.setText("Serving, but unreachable · " + name);
        else if (serving) statusLine.setText("Serving Piped · " + name);
        else if ("idle".equals(phase)) statusLine.setText("Not serving · " + name);
        else statusLine.setText(cap(phase) + "… · " + name);

        StringBuilder d = new StringBuilder();
        JSONArray parts = s.optJSONArray("parts");
        if (parts != null && parts.length() > 0) {
            int running = 0;
            for (int i = 0; i < parts.length(); i++) {
                if ("running".equals(parts.optJSONObject(i).optString("state"))) running++;
            }
            d.append(running).append(" of ").append(parts.length()).append(" parts running");
        }
        JSONObject check = s.optJSONObject("check");
        if (check != null) d.append(d.length() > 0 ? " · " : "").append(check.optBoolean("ok") ? "checks ok" : "checks failing");
        if (reach != null) d.append(d.length() > 0 ? "\n" : "").append(reachText(reach));
        if (ts != null && "NeedsLogin".equals(ts.optString("state"))) d.append(" · sign in to Tailscale below");
        if (host != null && !host.optBoolean("keySet")) d.append(" · Piped key needed below");
        String err = s.optString("lastError");
        if (!err.isEmpty()) d.append("\n").append(err);
        statusDetail.setText(d.toString());

        boolean busy = "starting".equals(phase) || "updating".equals(phase) || "stopping".equals(phase);
        connectBtn.setVisibility(serving ? View.GONE : View.VISIBLE);
        connectBtn.setEnabled(!busy && host != null && host.optBoolean("keySet"));
        disconnectBtn.setVisibility(serving || "starting".equals(phase) ? View.VISIBLE : View.GONE);
    }

    private static int reachedRelays(JSONObject reach) {
        JSONArray relays = reach.optJSONArray("relays");
        int ok = 0;
        for (int i = 0; relays != null && i < relays.length(); i++) {
            if (relays.optJSONObject(i).optBoolean("ok")) ok++;
        }
        return ok;
    }

    /** "Reachable from the internet (3 of 3 relays)", or why not. */
    private static String reachText(JSONObject reach) {
        String error = reach.optString("error");
        if (!error.isEmpty()) return "Not reachable from the internet: " + error;
        JSONArray relays = reach.optJSONArray("relays");
        int total = relays == null ? 0 : relays.length();
        int ok = reachedRelays(reach);
        StringBuilder t = new StringBuilder(ok == total ? "Reachable from the internet"
            : ok == 0 ? "Not reachable from the internet" : "Partly reachable from the internet");
        t.append(" (").append(ok).append(" of ").append(total).append(" relays)");
        for (int i = 0; relays != null && i < relays.length(); i++) {
            JSONObject r = relays.optJSONObject(i);
            if (!r.optBoolean("ok")) t.append("\n").append(r.optString("ip")).append(": ").append(r.optString("error"));
        }
        return t.toString();
    }

    private void action(String path) {
        String t = token();
        if (t == null) return;
        Util.IO.execute(() -> {
            String msg;
            try {
                JSONObject r = HostApi.call(t, "POST", path);
                msg = r.optString("error", "");
            } catch (Exception e) {
                msg = e.getMessage();
            }
            String m = msg;
            Util.MAIN.post(() -> {
                if (m != null && !m.isEmpty()) Toast.makeText(this, m, Toast.LENGTH_LONG).show();
                poll();
            });
        });
    }

    private void startHostd() {
        try {
            Termux.run(this, "sonare-host", new String[] {"start"}, r -> {
                if (!r.ok()) Toast.makeText(this, "Couldn't start it: " + r, Toast.LENGTH_LONG).show();
                webLoaded = false;
                render();
                poll();
            });
            Toast.makeText(this, "Starting sonare-hostd…", Toast.LENGTH_SHORT).show();
        } catch (RuntimeException e) {
            Toast.makeText(this, "Termux refused: " + e.getMessage(), Toast.LENGTH_LONG).show();
        }
    }

    // ---- WebView: sonare-hostd's own dashboard

    private void setUpWebView() {
        WebSettings ws = web.getSettings();
        ws.setJavaScriptEnabled(true);
        ws.setDomStorageEnabled(true);
        web.setWebChromeClient(new WebChromeClient());
        web.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest req) {
                Uri u = req.getUrl();
                if ("127.0.0.1".equals(u.getHost())) return false;
                // The Tailscale sign-in link and anything else external open in the browser.
                startActivity(new Intent(Intent.ACTION_VIEW, u));
                return true;
            }
        });
    }

    @Override
    public void onBackPressed() {
        if (web != null && web.getVisibility() == View.VISIBLE && web.canGoBack()) web.goBack();
        else super.onBackPressed();
    }

    // ---- Actions

    private void install(Termux.App app) {
        if (Build.VERSION.SDK_INT >= 26 && !getPackageManager().canRequestPackageInstalls()) {
            Toast.makeText(this, "Allow Sonare Host to install apps, then press Install again.", Toast.LENGTH_LONG).show();
            startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + getPackageName())));
            return;
        }
        installing = app.label;
        installMsg = "Starting…";
        render();
        Util.IO.execute(() -> {
            String error = null;
            try {
                Installer.install(this, app, m -> Util.MAIN.post(() -> {
                    installMsg = m;
                    render();
                }));
            } catch (Exception e) {
                error = e.getMessage();
            }
            String err = error;
            Util.MAIN.post(() -> {
                installing = null;
                if (err != null) Toast.makeText(this, err, Toast.LENGTH_LONG).show();
                render();
            });
        });
    }

    @Override
    public void onRequestPermissionsResult(int code, String[] perms, int[] results) {
        refresh();
    }

    private void launch(String pkg) {
        Intent i = getPackageManager().getLaunchIntentForPackage(pkg);
        if (i != null) startActivity(i);
        else Toast.makeText(this, pkg + " isn't installed", Toast.LENGTH_SHORT).show();
    }

    private void appSettings(String pkg) {
        startActivity(new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:" + pkg)));
    }

    // ---- Small view helpers

    private int dp(int v) {
        return (int) TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics());
    }

    private TextView text(String s, int sp, boolean bold) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(TypedValue.COMPLEX_UNIT_SP, sp);
        if (bold) t.setTypeface(Typeface.DEFAULT_BOLD);
        return t;
    }

    private Button button(String label) {
        Button b = new Button(this);
        b.setText(label);
        b.setAllCaps(false);
        return b;
    }

    private LinearLayout row() {
        LinearLayout r = new LinearLayout(this);
        r.setOrientation(LinearLayout.HORIZONTAL);
        r.setGravity(Gravity.CENTER_VERTICAL);
        return r;
    }

    private LinearLayout card(String title, String detail) {
        LinearLayout c = new LinearLayout(this);
        c.setOrientation(LinearLayout.VERTICAL);
        c.setPadding(0, dp(16), 0, dp(4));
        c.addView(text(title, 16, true));
        TextView d = text(detail, 14, false);
        d.setPadding(0, dp(4), 0, dp(4));
        c.addView(d);
        return c;
    }

    private static String cap(String s) {
        return s.isEmpty() ? s : Character.toUpperCase(s.charAt(0)) + s.substring(1);
    }
}
