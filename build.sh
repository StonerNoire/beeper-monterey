#!/bin/bash
# Builds "Beeper Monterey.app" into dist/. On a Mac it also makes the DMG. Needs Go 1.21 or newer.
set -eu
cd "$(dirname "$0")"
APP="dist/Beeper Monterey.app/Contents"
mkdir -p "$APP/MacOS" "$APP/Resources"
# Go 1.26 is the last version whose programs run on macOS 12.
(cd helper && GOTOOLCHAIN=go1.26.0 CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o "../$APP/Resources/beeper-media-helper" .)
cp app/Info.plist "$APP/"
cp app/launch "$APP/MacOS/"
cp app/beeper-monterey-fix.sh "$APP/Resources/"
chmod 755 "$APP/MacOS/launch" "$APP/Resources/"*
cp "app/Read Me First.txt" dist/
mkdir -p dist/Source
cp helper/* dist/Source/
cp -R licenses dist/Source/Licenses
if [ "$(uname -s)" = Darwin ]; then
  [ -e dist/Applications ] || ln -s /Applications dist/Applications
  hdiutil create -volname "Beeper Monterey" -srcfolder dist -format UDZO -ov Beeper-Monterey.dmg
fi
echo "Done. The app is in dist/"
