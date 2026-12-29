# Build All Platforms — Quick Reference

> ⚠️ **SIGNALING SERVER MUST STAY ALWAYS ON.** It runs on the VPS as a systemd service
> (`natproxy-signaling.service`) that auto-starts on boot and self-restarts if killed.
> NEVER `systemctl stop` it or shut down the VPS — every connection needs it for the P2P intro.
> If you ever do stop it for testing, IMMEDIATELY restart: `systemctl start natproxy-signaling`.
> Repo: https://github.com/william165-bot/cdnnetshareX


## Prereqs (one-time)
- Flutter SDK stable + `flutter doctor` green
- Android Studio (SDK+NDK), Java 17
- Go 1.23+, then: `go install golang.org/x/mobile/cmd/gomobile@latest && gomobile init`

## Android (APK)
    ./build-all.sh
Output: build/app/outputs/flutter-apk/app-release.apk

## iOS (IPA) — MAC ONLY REQUIRED
Requires a Mac with Xcode (Apple rule, no workaround).
    cd ios && pod install && cd ..
    flutter build ipa --release
Output: build/ios/ipa/*.ipa
NOTE: golib must be built for iOS too:
    cd golib && gomobile bind -target=ios -ldflags="-checklinkname=0" -o ../ios/Golib.xcframework ./

## Desktop
    flutter build linux     # Linux
    flutter build macos     # macOS (needs Mac)
    flutter build windows   # Windows

## CLI (fastest test, no Flutter needed)
    cd natproxy-cli && go build -ldflags="-checklinkname=0" -o natproxy .
    ./natproxy serve --relay-addr <cheap-box-ip>:3478   # my new flag

## Your VPS backend is pre-configured in .env (162.35.181.10:5601/5602)
