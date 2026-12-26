#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
mode=${1:-run}
case "$mode" in
  run|--verify|--build|--install) ;;
  *) echo "usage: $0 [--build|--verify|--install]" >&2; exit 2 ;;
esac
bundle="$PWD/dist/Drop By.app"
destination="$bundle"
configuration=debug
if [[ "$mode" == --install ]]; then
  destination="$HOME/Applications/Drop By.app"
  configuration=release
fi
swift build --package-path macOS -c "$configuration" --product DropByMac
binary=$(swift build --package-path macOS -c "$configuration" --show-bin-path)/DropByMac
mkdir -p dist
stage=$(mktemp -d "$PWD/dist/stage.XXXXXX")
trap 'rm -rf "$stage"' EXIT
contents="$stage/Drop By.app/Contents"
mkdir -p "$contents/MacOS" "$contents/Resources" "$stage/DropBy.iconset"
cp "$binary" "$contents/MacOS/"
cp macOS/Info.plist "$contents/"
cp macOS/Session.js "$contents/Resources/"
swift macOS/Icon.swift macOS/AppIcon.png "$stage/DropBy.iconset"
iconutil -c icns "$stage/DropBy.iconset" -o "$contents/Resources/DropBy.icns"
codesign --force --sign - "$stage/Drop By.app"
codesign --verify --strict "$stage/Drop By.app"

# 只退出这次要重建的客户端。让客户端先保存草稿，绝不向同名的 Go 服务发信号。
if [[ -d "$destination" ]]; then
  swift - "$destination" "$mode" <<'SWIFT'
import AppKit
let target = URL(fileURLWithPath: CommandLine.arguments[1]).standardizedFileURL
for running in NSRunningApplication.runningApplications(withBundleIdentifier: "ai.dropby.mac")
    where running.bundleURL?.standardizedFileURL == target {
    // 单独构建不应中断正在使用的调试副本，也不能替换它的资源目录。
    if CommandLine.arguments[2] == "--build" {
        print("调试副本正在运行，请先退出再构建。")
        exit(1)
    }
    running.terminate()
    let end = Date().addingTimeInterval(10)
    while !running.isTerminated && Date() < end { RunLoop.current.run(until: Date().addingTimeInterval(0.1)) }
    if !running.isTerminated { print("请先在 Drop By 里完成未保存的操作并退出。"); exit(1) }
}
SWIFT
fi

mkdir -p "$(dirname "$destination")"
if [[ -e "$destination" ]]; then
  [[ "$(plutil -extract CFBundleIdentifier raw "$destination/Contents/Info.plist")" == ai.dropby.mac ]] || exit 1
  mv "$destination" "$stage/previous.app"
fi
if ! mv "$stage/Drop By.app" "$destination"; then
  if [[ -e "$stage/previous.app" ]]; then
    # 回滚本身失败时留下原应用，不能被清理临时目录的 trap 一起删除。
    mv "$stage/previous.app" "$destination" || { trap - EXIT; echo "原应用保留在 $stage/previous.app" >&2; }
  fi
  exit 1
fi
echo "$destination"
if [[ "$mode" == --build ]]; then exit 0; fi
launch=(/usr/bin/open -n)
if [[ -n "${DROPBY_ADDR:-}" ]]; then launch+=(--env "DROPBY_ADDR=$DROPBY_ADDR"); fi
launch+=("$destination")
"${launch[@]}"
if [[ "$mode" == --verify ]]; then
  sleep 2
  pgrep -x DropByMac
fi
