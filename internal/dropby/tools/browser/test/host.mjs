// Go 集成测试的独立 Chrome。模拟已配对的用户，在主服务进程重启期间继续持有网页。
// 配对值经仅本机可读的临时文件提供。stdout 只报告测试地址，不打印配对值。
import { writeFile } from 'node:fs/promises';
import { once } from 'node:events';
import { isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';

const profile = await isolatedProfile();
const answer = '回信编号 ' + crypto.randomUUID();
const site = await startFixture({ reply: answer });
try {
  await profile.control.goto(site.login);
  await writeFile(process.argv[2], profile.token, { mode: 0o600 });
  console.log(JSON.stringify({ endpoint: profile.endpoint, home: site.home, answer }));
  process.stdin.resume();
  await once(process.stdin, 'end');
} finally {
  site.close();
  await profile.close();
}
