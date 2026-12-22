#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"

app=build/Terrace.app
contents="$app/Contents"
icons=build/AppIcon.iconset
source_icon=../../static/icons/icon-512.png
test -s "$source_icon"
swift build -c release
binary="$(swift build -c release --show-bin-path)/TerraceDesktop"
rm -rf "$app" "$icons"
mkdir -p "$contents/MacOS" "$contents/Resources" "$icons"
install -m 755 "$binary" "$contents/MacOS/Terrace"
install -m 644 Info.plist "$contents/Info.plist"

for size in 16 32 128 256 512; do
    base="$icons/icon_${size}x${size}"
    sips -z "$size" "$size" "$source_icon" --out "$base.png" >/dev/null
    double=$((size * 2))
    sips -z "$double" "$double" "$source_icon" --out "$base@2x.png" >/dev/null
done
iconutil -c icns "$icons" -o "$contents/Resources/AppIcon.icns"

test -x "$contents/MacOS/Terrace"
test -s "$contents/Resources/AppIcon.icns"
plutil -lint "$contents/Info.plist"
file "$contents/MacOS/Terrace"
codesign --force --deep --sign - "$app"
codesign --verify --deep --strict --verbose=2 "$app"
echo "Built $app"
