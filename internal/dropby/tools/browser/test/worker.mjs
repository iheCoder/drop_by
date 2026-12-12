// 一次性实验用独立组，注入测试页和临时 Chrome。操作、回执和取消走正式 Worker。
import { randomUUID } from 'node:crypto';
import { startVisualFixture } from './visual-fixture.mjs';
import { dailyProfile, isolatedProfile } from './profile.mjs';
import { startFixture } from './fixture.mjs';
import { runWorker } from '../worker.mjs';

const reply = (data) => process.stdout.write(JSON.stringify(data) + '\n');
let site;
try {
  if (process.argv.includes('--visual')) {
    site = await startVisualFixture();
    reply({ url: site.url, cards: site.cards });
  } else if (process.argv.includes('--fixture')) {
    const answer = '回信编号 ' + randomUUID();
    site = await startFixture({ reply: answer });
    reply({ url: site.home, answer });
  }
  await runWorker({
    profileForConnection: process.argv.includes('--profile') ? dailyProfile : isolatedProfile,
    name: 'Drop By · ' + randomUUID(), closeTabs: true,
  });
} finally {
  site?.close();
}
