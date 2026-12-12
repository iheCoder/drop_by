// 父进程只维护本地站点。第一个执行进程在未断开扩展时异常退出，第二个进程从同一个组接续。
import assert from 'node:assert/strict';
import { fork } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { dailyProfile, isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';
import { connect } from '../session.mjs';

if (process.argv.includes('--worker')) {
  const [options] = await once(process, 'message');
  const { home, nonce, resume } = options;
  const browser = await connect(options);
  try {
    const pages = browser.contexts()[0].pages();
    assert.equal(pages.length, 1);
    const page = pages[0];
    if (!resume) {
      assert.ok(page.url() === 'about:blank');
      await page.goto(home);
      await page.getByRole('textbox').fill(nonce);
      // 刻意不做清理，只终止本实验产生的执行进程。未提交的输入值不在 URL 或服务端。
      process.kill(process.pid, 'SIGKILL');
    }
    assert.ok(page.url() === home + '/', '未找回原页面');
    assert.equal(await page.getByRole('textbox').inputValue(), nonce);
    console.log('worker', process.pid, 'recovered unsent text after SIGKILL');
    await page.close();
  } finally {
    await browser.close();
    process.disconnect();
  }
} else {
  const profile = await (process.argv.includes('--profile') ? dailyProfile() : isolatedProfile());
  const fixture = await startFixture();
  const nonce = randomUUID();
  try {
    for (const resume of [false, true]) {
      const worker = fork(new URL(import.meta.url), ['--worker']);
      const exited = once(worker, 'exit');
      worker.send({
        endpoint: profile.endpoint,
        token: profile.token,
        name: 'Drop By · restart ' + nonce,
        home: fixture.home,
        nonce,
        resume,
        timeout: Number(process.env.DROPBY_PROBE_TIMEOUT_MS || 30000),
      });
      const [code, signal] = await exited;
      console.log('worker', worker.pid, { code, signal });
      if (!resume) assert.equal(signal, 'SIGKILL');
      else assert.equal(code, 0);
    }
  } finally {
    fixture.close();
    await profile.close();
  }
}
