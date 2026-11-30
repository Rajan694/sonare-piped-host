# Phone control API (backend → phone)

How the Sonare backend reads a phone's live status and tells it what to do, so the admin page
can manage phones remotely. The backend reaches each phone at its registered `api_url`, which
is the phone's Funnel address. It sends the same `X-Sonare-Key` it uses for Piped. The paths are
handled by sonare-hostd itself and never forwarded to Piped. They work whether or not the phone
is serving, because a released phone keeps its Funnel address up.

All paths are under `/_sonare/` on the API port (:443):

| Method | Path | What it does | Answer |
| --- | --- | --- | --- |
| GET | `/_sonare/status` | Live status (below) | 200 JSON |
| GET | `/_sonare/ping` | Nothing: proof that the way in works (the phone's own reachability probe uses it) | 204 |
| POST | `/_sonare/connect` | Start serving: parts up, checks run, gate open, then claim (or register as standby) | 202 `{"status":"connecting"}` |
| POST | `/_sonare/disconnect` | Stop serving: gate answers 503, parts stop, release | 200 `{"status":"stopped"}` |
| POST | `/_sonare/check` | Run the Piped checks now (only while serving) | 200 check result, or 409 `{"error":"not serving"}` |
| POST | `/_sonare/update` | Download changed parts; restart them if serving | 202 `{"status":"updating"}` |

- **Auth:** `X-Sonare-Key: <PIPED_KEY>`. A missing or wrong key gets 403. A method other than the
  one listed gets 405. The POST bodies are empty.
- **Timeouts:** status answers in well under a second, and check can take up to 3 minutes.
  connect and update return at once; the admin page follows their progress by polling status.

## `GET /_sonare/status`

```jsonc
{
  "version": "0.2.0",                     // sonare-hostd
  "host": { "uuid": "…", "name": "Realme X2", "hostname": "sonare-host-realme-x2",
            "mode": "handover", "priority": 100, "keySet": true },
  "phase": "serving",                     // idle | updating | starting | serving | stopping
  "serving": true,
  "lastError": "…",                       // optional
  "publicUrl": "https://sonare-host-realme-x2.tailb61775.ts.net",
  "tailscale": { "state": "Running", "dnsName": "…", "ips": ["100.…"], "serving": true, "certOk": true },
  "gates": { "api":   { "serving": true, "requests": 120, "bytesOut": 52000 },
             "media": { "serving": true, "requests": 30,  "bytesOut": 120000000 } },
  "parts": [ { "name": "bg-helper", "state": "running", "pid": 123, "since": "…", "restarts": 0, "lastError": "" },
             { "name": "piped-proxy", … }, { "name": "piped", … } ],
  "bundle": { "ready": true, "version": "0.1.1", "sources": { "jre": "…", "piped": "…", "bg": "…", "proxy": "…" } },
  "check": { "at": "…", "ok": true, "steps": [ { "name": "search", "ok": true, "detail": "…", "ms": 870 }, … ] },
  // The phone pinging its own public address through each Funnel relay, every 90 s (4 min on
  // metered networks). The checks above run against 127.0.0.1, so only this says whether the
  // internet (the backend) can get in. "error" is set when the name doesn't resolve.
  "reach": { "at": "…", "ok": true, "relays": [ { "ip": "176.58.90.46", "ok": true, "ms": 310 }, … ] },
  "progress": { "jre": [12000000, 77000000] },   // only while downloading
  "startedAt": "…",
  "backend": { "url": "https://api.sonare.vip", "action": "claim", "at": "…",
               "reply": { "ok": true, "you": "active", "epoch": 1, "active": { … } }, "lastError": "" },
  "device": {
    "model": "RMX1992", "android": "11",
    "battery": { "level": 91, "temperature": 33.1, "charging": true, "health": "GOOD" },  // null if unknown
    "network": { "type": "wifi", "metered": false },                                     // wifi | mobile | unknown
    "data": { "month": "2026-11", "wifiBytes": 120000000, "mobileBytes": 0 }             // bytes out through Funnel
  }
}
```

Every field may be missing on older phones; treat absent as unknown.
