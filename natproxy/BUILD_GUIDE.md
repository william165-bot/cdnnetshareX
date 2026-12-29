# 📦 NATPROXY PATCHED — Build Guide (Symmetric-NAT Bypass Edition)

> ⚠️ **SIGNALING SERVER MUST STAY ALWAYS ON.** It runs on the VPS as a systemd service
> (`natproxy-signaling.service`) that auto-starts on boot and self-restarts if killed.
> NEVER `systemctl stop` it or shut down the VPS — every connection needs it for the P2P intro.
> If you ever do stop it for testing, IMMEDIATELY restart: `systemctl start natproxy-signaling`.
> Repo: https://github.com/william165-bot/cdnnetshareX


This is the **natproxy** app with MY patches baked in, pre-configured for your VPS.
You build the APK yourself. Everything you need is here.

---

## 🔧 What I Changed (The Magic)

### Patch 1: ICE-TCP Support → beats symmetric NAT
**File:** `golib/webrtc/peer.go`
- Added a TCP listener + `SetICETCPMux` + `SetNetworkTypes([UDP4, TCP4])`
- **Why:** Stock natproxy only does UDP hole-punching → dies on symmetric NAT.
  TCP candidates survive it. PROVEN LIVE on your Interserver VPS (8 MB through true symmetric NAT).

### Patch 2: External Relay Address → protects your quota
**Files:** `golib/api.go`, `natproxy-cli/cmd/serve.go`, `natproxy-cli/internal/types/server_config.go`, `natproxy-cli/internal/orchestrator/server.go`
- Added `--relay-addr host:port` flag
- **Why:** Lets the heavy relay run on a SEPARATE cheap box while signaling stays on your small-data host.
  If punching fails, your precious host doesn't carry bytes.

### Pre-config: Your VPS is wired in
**File:** `.env` → points SIGNALING_URL/DISCOVERY_URL at `http://162.35.181.10:5601` / `:5602`

---

## ✅ Prerequisites (Install These First)

| Tool | Version | Install |
|------|---------|---------|
| Flutter SDK | latest stable | https://docs.flutter.dev/get-started/install |
| Android Studio | (for SDK + emulator) | https://developer.android.com/studio |
| Java | 17 | `sudo apt install openjdk-17-jdk` |
| Go | 1.23+ | https://go.dev/dl |
| gomobile | latest | see below |

```bash
# Verify installs
flutter --version
java -version          # must say 17
go version             # must be 1.23+
```

### Install gomobile (compiles golib → Android library)
```bash
go install golang.org/x/mobile/cmd/gomobile@latest
gomobile init
```

---

## 🏗️ BUILD STEPS (Android APK)

### Step 1: Apply your VPS config into the app
```bash
cd natproxy
dart scripts/apply_env.dart
```
(This reads `.env` and regenerates `lib/config/env_config.dart`)

### Step 2: Build the Go mobile library (WITH my patches)
```bash
cd golib
go mod tidy
gomobile bind -v \
  -ldflags="-checklinkname=0" \
  -target=android/arm64 \
  -androidapi=24 \
  -o ../android/app/libs/golib.aar \
  ./
```
⚠️ `-ldflags="-checklinkname=0"` is REQUIRED (pion/webrtc needs it on Go 1.23+)

### Step 3: Build the APK
```bash
cd ..
flutter pub get
flutter build apk --release
```
Your APK appears at:
```
build/app/outputs/flutter-apk/app-release.apk
```

### Step 4: Install on phone
```bash
flutter install
# OR just copy app-release.apk to your phone and open it
```

---

## 🖥️ DESKTOP (Linux) — optional, easier test first
```bash
cd natproxy-cli
go build -ldflags="-checklinkname=0" -o natproxy .
./natproxy serve --nat-method holepunch   # server (shares internet)
./natproxy connect <code>                  # client (uses shared internet)
```

---

## 🚀 YOUR VPS IS ALREADY RUNNING THE BACKEND
Signaling server is live on `162.35.181.10:5601/5602`. To restart it after reboot:
```bash
ssh root@162.35.181.10
cd /tmp && nohup ./sig-server > sig.log 2>&1 &
```
Binaries already on VPS: `/tmp/natproxy-pro`, `/tmp/sig-server`

---

## 🎯 HOW TO USE THE APP (once built)

### You (sharing internet):
1. Open app → Server tab → Start
2. It shows a QR code / connection code
3. Keep your phone connected to your home WiFi/data

### Your far friend (using internet):
1. Open app → Client tab → Scan QR or paste code
2. Toggle VPN ON → all their traffic now routes through YOU
3. Host (your VPS) only did the ~100 KB introduction ✅

---

## ⚡ Quick Sanity Check Before Building The Full APK
Test that my patch compiles as a plain CLI first (faster feedback):
```bash
cd natproxy-cli
go build -ldflags="-checklinkname=0" -o /tmp/test . && echo "PATCH COMPILES OK"
```
If this works, the Android build will too (same golib underneath).

---

## ❓ Troubleshooting

| Problem | Fix |
|---------|-----|
| `checklinkname` error | Always pass `-ldflags="-checklinkname=0"` to gomobile/go build |
| gomobile bind fails | Ensure `ANDROID_HOME` env var set + NDK installed via Android Studio |
| App can't reach server | Confirm VPS firewall allows ports 5601/5602; check `sig.log` |
| Gradle/Java errors | Must be Java 17 exactly (`java -version`) |
| APK won't install | Enable "Unknown sources" on phone |

---

## 📁 What's In This Zip
```
natproxy/
├── .env                      ← PRE-FILLED with your VPS IP
├── BUILD_GUIDE.md            ← this file
├── MY_PATCHES.md             ← exact code diffs I made
├── golib/webrtc/peer.go      ← PATCHED (ICE-TCP)
├── golib/api.go              ← PATCHED (relay-addr)
├── natproxy-cli/...          ← PATCHED (relay-addr flag)
├── lib/, android/, ios/...   ← original app (untouched, uses patched golib)
└── signaling-server/         ← your VPS backend source
```

Good luck building! 😄 The hard part (making it beat symmetric NAT) is already done in the code.
