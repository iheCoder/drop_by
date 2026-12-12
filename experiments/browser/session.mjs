// 只用扩展分配给本次连接的页。Chrome 负责登录状态，执行端不导入、不导出 Cookie。
import { chromium } from 'playwright-core';

export async function connect({ endpoint, token, name, resume = false, closeTabs = false, timeout }) {
  if (!token) throw new Error('缺少 Playwright 扩展的配对令牌');
  return chromium.connectOverCDP(endpoint, {
    timeout,
    noDefaults: true,
    headers: {
      'x-playwright-extension-token': token,
      'x-playwright-extension-client-name': 'Drop By Lab',
      'x-playwright-extension-tab-group-title': name,
      'x-playwright-extension-background': 'true',
      'x-playwright-extension-close-tabs-on-disconnect': String(closeTabs),
      'x-playwright-extension-resume-session': String(resume),
    },
  });
}
