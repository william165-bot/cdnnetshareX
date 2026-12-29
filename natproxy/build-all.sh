#!/bin/bash
# Build NATProxy patched app for ALL platforms. Run prerequisites first (see BUILD_ALL.md).
set -e
echo "[1/4] Applying .env (your VPS IP) into Dart config..."
dart scripts/apply_env.dart || echo "  (skip if env_config already set)"

echo "[2/4] Building Android gomobile library (with ICE-TCP patch)..."
cd golib && go mod tidy
gomobile bind -v -ldflags="-checklinkname=0" \
  -target=android/arm64,android/arm -androidapi=24 \
  -o ../android/app/libs/golib.aar ./
cd ..

echo "[3/4] Building Android APK..."
flutter pub get
flutter build apk --release
echo "APK -> build/app/outputs/flutter-apk/app-release.apk"

echo "[4/4] Desktop (optional): flutter build linux / macos / windows"
