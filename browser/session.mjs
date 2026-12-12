// 只用扩展分配给本次连接的页。Chrome 负责登录状态，执行端不导入、不导出 Cookie。
import { chromium } from 'playwright-core';
import { readFile } from 'node:fs/promises';

// 配对值只从本机读取，不进入工具参数、进程命令行或对话。
export async function dailyProfile() {
  const value = process.env.DROPBY_BROWSER_TOKEN || process.env.PLAYWRIGHT_MCP_EXTENSION_TOKEN ||
    await readFile(process.env.DROPBY_BROWSER_TOKEN_FILE || new URL('../data/browser-experiment.token', import.meta.url), 'utf8');
  return {
    endpoint: process.env.DROPBY_BROWSER_ENDPOINT || 'extension://chrome/Default',
    token: value.trim().replace(/^PLAYWRIGHT_MCP_EXTENSION_TOKEN=/, ''),
    close: async () => {},
  };
}

export async function connect({ endpoint, token, name, resume = false, closeTabs = false, timeout }) {
  if (!token) throw new Error('缺少 Playwright 扩展的配对令牌');
  return chromium.connectOverCDP(endpoint, {
    timeout,
    noDefaults: true,
    headers: {
      'x-playwright-extension-token': token,
      'x-playwright-extension-client-name': 'Drop By',
      'x-playwright-extension-tab-group-title': name,
      'x-playwright-extension-background': 'true',
      'x-playwright-extension-close-tabs-on-disconnect': String(closeTabs),
      'x-playwright-extension-resume-session': String(resume),
    },
  });
}
