// 只用扩展分配给本次连接的页。Chrome 负责登录状态，执行端不导入、不导出 Cookie。
import { chromium } from 'playwright-core';
import { readFile } from 'node:fs/promises';

// 配对值由 Worker 在本机读取，不作为成员工具参数，也不放进启动 Node 的命令行。
// Playwright Core 1.66.0 连接扩展时会把带令牌的连接 URL 作为参数交给 Chrome。
export async function dailyProfile() {
  const value = process.env.DROPBY_BROWSER_TOKEN || process.env.PLAYWRIGHT_MCP_EXTENSION_TOKEN ||
    await readFile(process.env.DROPBY_BROWSER_TOKEN_FILE || new URL('../../../../data/browser-experiment.token', import.meta.url), 'utf8');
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
