import { chromium } from 'playwright-core';
import { cp, mkdtemp, readdir, rm } from 'node:fs/promises';
import { homedir, tmpdir } from 'node:os';
import { join } from 'node:path';

const extensionId = 'mmlmfjhmonkocbjadbfplnigmagldckm';

export { dailyProfile } from '../session.mjs';

export async function isolatedProfile() {
  const root = await mkdtemp(join(tmpdir(), 'dropby-browser-'));
  let owner;
  const close = async () => {
    await owner?.close();
    await rm(root, { recursive: true, force: true });
  };
  try {
    // 仅复用公开的扩展程序文件，测试资料、配对值和登录态都在全新目录中产生。
    const base = join(homedir(), 'Library/Application Support/Google/Chrome/Default/Extensions', extensionId);
    let source = process.env.DROPBY_EXTENSION_DIR;
    if (!source) {
      const versions = (await readdir(base))
        .filter((s) => /^\d/.test(s))
        .sort((a, b) => a.localeCompare(b, 'en', { numeric: true }));
      if (!versions.length) throw new Error('找不到 Playwright 扩展。可用 DROPBY_EXTENSION_DIR 指定解压目录。');
      source = join(base, versions.at(-1));
    }
    const extension = join(root, 'extension');
    await cp(source, extension, { recursive: true, filter: (path) => !path.endsWith('/_metadata') });
    const userDataDir = join(root, 'profile');
    const executablePath = process.env.DROPBY_TEST_CHROME || chromium.executablePath();
    owner = await chromium.launchPersistentContext(userDataDir, {
      executablePath,
      headless: false,
      args: ['--disable-extensions-except=' + extension, '--load-extension=' + extension],
    });
    const control = owner.pages()[0];
    await control.goto('chrome-extension://' + extensionId + '/manage.html');
    const value = await control.locator('.auth-token-code').innerText();
    const token = value.trim().replace(/^PLAYWRIGHT_MCP_EXTENSION_TOKEN=/, '');
    await control.goto('about:blank');
    const endpoint = 'extension://chromium/Default?' + new URLSearchParams({ executablePath, userDataDir });
    return { owner, control, endpoint, token, close };
  } catch (error) {
    await close();
    throw error;
  }
}
