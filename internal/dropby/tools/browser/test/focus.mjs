// CDP 接管页面后网页自己报告的焦点可能失真。在 macOS 侧只比较前台应用和选中页 ID，不取用户标签页内容。
import { execFileSync } from 'node:child_process';

export function focusMonitor() {
  if (process.platform !== 'darwin') return () => {};
  const allowed =
    execFileSync(
      'swift',
      [
        '-e',
        `import AppKit; import Carbon
    let app = NSAppleEventDescriptor(bundleIdentifier:"com.google.Chrome")
    print(AEDeterminePermissionToAutomateTarget(app.aeDesc, typeWildCard, typeWildCard, false))`,
      ],
      { encoding: 'utf8' },
    ).trim() === '0';
  const sample = () =>
    JSON.parse(
      execFileSync(
        'osascript',
        [
          '-l',
          'JavaScript',
          '-e',
          `
    ObjC.import('AppKit')
    const app = $.NSWorkspace.sharedWorkspace.frontmostApplication.bundleIdentifier.js
    const chrome = Application('Google Chrome')
    const id = ${allowed} && chrome.running() && chrome.windows.length ? chrome.windows[0].activeTab.id() : null
    JSON.stringify({app,id})`,
        ],
        { encoding: 'utf8' },
      ),
    );
  const before = sample();
  return (stage) => {
    const now = sample();
    console.log('focus', stage, {
      sameApp: now.app === before.app,
      sameSelectedTab: before.id === null ? 'unavailable' : now.id === before.id,
    });
  };
}
