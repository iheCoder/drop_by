// 在采样或判断返回时推进到截止点。使用独立进程的时钟，避免真实计时抖动。
import assert from 'node:assert/strict';
import { waitFor } from '../wait.mjs';

for (const mode of ['wake', 'continue', 'added', 'updated', 'stable', 'beforeJudge', 'unchanged']) {
  let now = 0, decisions = 0;
  globalThis.performance = { now: () => now };
  const state = {};
  const decide = mode === 'wake' || mode === 'continue';
  const same = mode === 'unchanged' || mode === 'stable';
  const condition = decide || mode === 'beforeJudge' ? { interest: '检查发布结果' }
    : mode === 'stable' ? { change: 'stable', stable_ms: 50 } : { change: mode === 'unchanged' ? 'updated' : mode };
  let samples = 0;
  const waiting = waitFor({
    id: 'tab', state, before: { tab: 'tab', snapshot: 'old' }, opts: { timeout: 100 },
    input: { view: 'structure', compare_to: 'base', ...condition },
    tabs: { snapshot: async () => {
      samples++;
      now = mode === 'stable' && samples === 1 ? 0 : decide ? 95 : 100;
      return same ? 'old' : 'new';
    } },
    journal: { mark: () => 0, list: async () => ({ coverage: {}, events: [] }) },
    page: { waitForTimeout: async ms => { assert.ok(now < 100); now += ms; } },
    judge: async () => { decisions++; now = 100; return mode === 'wake'; },
  });
  if (['continue', 'beforeJudge', 'unchanged'].includes(mode)) await assert.rejects(waiting, /等待已达/);
  else await waiting;
  assert.equal(samples, mode === 'stable' ? 2 : 1);
  assert.equal(decisions, decide ? 1 : 0);
  assert.equal(state.archive.wait_end.snapshot, same ? 'old' : 'new');
  if (decide) assert.equal(state.archive.wait_batches[0].wake, mode === 'wake');
  if (mode === 'wake') assert.ok(state.wait.trigger);
}
console.log('deadline keeps finished decisions and observations without starting more work OK');
