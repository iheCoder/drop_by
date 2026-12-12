import { dailyProfile } from './session.mjs';
import { runWorker } from './worker.mjs';

// 标签页属于成员。服务正常退出、取消工作或进程崩溃都不关闭成员的页面。
await runWorker({
  profileForConnection: dailyProfile,
  name: process.env.DROPBY_BROWSER_SESSION,
  resume: true,
  closeTabs: false,
});
