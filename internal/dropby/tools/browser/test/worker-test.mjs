// 无模型费用，经过和 Go 实验入口相同的标准输入输出。只使用临时测试配置。
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';

const worker = fileURLToPath(new URL('./worker.mjs', import.meta.url));
function start(args, env = process.env) {
  const proc = spawn(process.execPath, [worker, ...args], { stdio: ['pipe', 'pipe', 'inherit'], env });
  const ended = once(proc, 'exit');
  const lines = createInterface({ input: proc.stdout })[Symbol.asyncIterator]();
  const read = async () => JSON.parse((await lines.next()).value);
  let current;
  const call = async (action, params = {}) => {
    proc.stdin.write(JSON.stringify({ current, input: { action, ...params } }) + '\n');
    const response = await read();
    current = response.result.current;
    return response;
  };
  return {
    read, call,
    async run(action, params = {}) {
      const response = await call(action, params);
      assert.equal(response.error, undefined);
      return response.result;
    },
    async close() {
      proc.stdin.end();
      assert.deepEqual(await ended, [0, null]);
    },
  };
}

// 没用 browser 时即使没有可用浏览器也应正常结束。
await start([], { ...process.env, DROPBY_TEST_CHROME: '/nonexistent/dropby-browser' }).close();

const { run, read, call, close } = start(['--visual']);
try {
  const site = await read();
  const gallery = await run('goto', { url: site.url });
  // 已加载时页面状态等待可以立刻完成。成员明确要求等一段时间时，
  // 以进程外计时核对它没有被误当作已满足的加载条件。
  const startTime = performance.now();
  const delayed = await run('wait', { options: '{"time":400}', snapshot: false });
  assert.ok(performance.now() - startTime >= 380, '指定时长的等待提前返回');
  assert.equal(delayed.wait.type, 'duration');
  assert.ok(delayed.wait.elapsed_ms >= 380);
  const loaded = await run('wait', { options: '{"state":"load","timeout":2000}', snapshot: false });
  assert.equal(loaded.wait.type, 'load');
  const mixed = await call('wait', { text: '甲卡', options: '{"time":400}' });
  assert.match(mixed.error, /timeout/);
  assert.equal(mixed.result.execution, 'not_executed');
  // 参数错误直接返回给成员。下一次仍能用同一页、合法的零值和自定采样间隔。
  for (const [action, params, field] of [
    ['wait', { change: 'stable', stable_ms: -1 }, 'stable_ms'],
    ['wait', { change: 'stable', interval_ms: 0, stable_ms: 0 }, 'interval_ms'],
    ['wait', { interest: 'watch', limit: 0, timeout: 20 }, 'limit'],
    ['wait', { time: -1 }, 'time'],
    ['wait', { timeout: 0.5 }, 'timeout'],
    ['wait', { options: '{"timeout":-1}' }, 'timeout'],
    ['events', { offset: -1 }, 'offset'],
    ['events', { limit: 0 }, 'limit'],
    ['events', { limit: 1.5 }, 'limit'],
  ]) {
    const invalid = await call(action, params);
    assert.ok(invalid.error?.includes(field), JSON.stringify(invalid));
    assert.equal(invalid.result.execution, 'not_executed');
  }
  const stable = await run('wait', { change: 'stable', stable_ms: 0, timeout: 0, interval_ms: 1 });
  assert.equal(stable.tab, gallery.tab);
  assert.equal((await run('wait', { time: 0 })).wait.type, 'duration');
  assert.ok((await run('events', { offset: 0, limit: 1 })).events.length <= 1);
  // 真实 target=_blank。扩展未接管新页时仍有链接目标可用，不能暗中再导航一次。
  const link = gallery.snapshot.match(/link "甲卡" [^\n]*?\[ref=(\w+)\]/)[1];
  const clicked = await run('click', { ref: link });
  assert.equal(clicked.tab, gallery.tab);
  assert.equal(clicked.activity.target.linkTarget, '_blank');
  assert.equal(clicked.activity.target.href, site.url + 'card?card=0');
  assert.equal((await run('tabs')).current, gallery.tab);
  const card = await run('new', { url: site.url + 'card?card=0' });
  assert.notEqual(gallery.tab, card.tab);
  const found = await run('find', { text: '显影', options: '{"exact":true}' });
  const button = found.matches[0].match(/\[ref=(\w+)\]/)[1];
  assert.match((await run('observe', { ref: button })).snapshot, /button "显影"/);
  const another = await run('new', { url: site.url + 'card?card=1' });
  for (const [action, params] of [
    ['click', { ref: button }],
    ['screenshot', { options: JSON.stringify({ mask: [button] }) }],
  ]) {
    const rejected = await call(action, params);
    assert.match(rejected.error, /不属于当前页面/);
    assert.equal(rejected.result.execution, 'not_executed');
  }
  assert.ok(!(await run('observe')).snapshot.includes('已显影'));
  await run('close', { tab: another.tab });
  await run('click', { tab: card.tab, ref: button, snapshot: false });
  const ready = await run('wait', { text: '已显影' });
  assert.ok(!ready.snapshot.includes(site.cards[0].number));

  // 限定画布的 JPEG 与另一页的局部 PNG，核对实际编码、裁切和标签页选择。
  const canvas = ready.snapshot.match(/img "画卡" \[ref=(\w+)\]/)[1];
  const first = await run('screenshot', { ref: canvas, options: '{"type":"jpeg","quality":84}' });
  assert.equal(first.screenshot.mime, 'image/jpeg');
  assert.equal(Buffer.from(first.screenshot.data, 'base64').readUInt16BE(), 0xffd8);
  const second = await run('screenshot', {
    tab: gallery.tab,
    options: '{"scale":"css","clip":{"x":0,"y":0,"width":120,"height":80}}',
  });
  assert.equal(second.tab, gallery.tab);
  const png = Buffer.from(second.screenshot.data, 'base64');
  assert.equal(png.readUInt32BE(16), 120);
  assert.equal(png.readUInt32BE(20), 80);
  // 非当前页关闭不应影响默认目标。当前页消失后，绝不能在幸存页输入。
  const before = await run('new', { url: site.url });
  await run('observe', { tab: gallery.tab });
  await run('close', { tab: before.tab });
  assert.equal((await run('tabs')).current, gallery.tab);
  await run('close');
  assert.match((await call('press', { key: 'Enter' })).error, /标签页/);
  assert.equal((await run('observe', { tab: card.tab })).tab, card.tab);
  assert.equal((await run('press', { key: 'End' })).tab, card.tab);
  // 切换前解析选项或建页失败时，下一次未指定目标的提交不得传给上一页。
  for (const action of ['new', 'observe']) {
    assert.ok((await call(action, { tab: 'other', options: '{' })).error);
    assert.match((await call('press', { key: 'Enter' })).error, /标签页/);
    await run('observe', { tab: card.tab });
  }
  // observe 自己未拿到快照时不能误记为已完成。附带快照失败时点击的事实仍然保留。
  const rejected = await call('screenshot', { options: '{"path":"unused.png"}' });
  assert.equal(rejected.result.execution, 'not_executed');
  const failed = await call('observe', { ref: canvas.replace(/e\d+$/, 'e99999'), options: '{"timeout":200}' });
  assert.ok(failed.error);
  assert.notEqual(failed.result.execution, 'completed');

  // 同一页上查找多项、局部观察或请求普通文本，都不能让其他仍在页面上的
  // 按钮凭空消失。用真实遮罩、等待结果和点击反馈检查实际定位。
  const controls = await run('goto', { url: site.url + 'refs' });
  const cancel = controls.snapshot.match(/button "取消" \[ref=(\w+)\]/)[1];
  const secondRegion = controls.snapshot.match(/region "乙" \[ref=(\w+)\]/)[1];
  const shot = async (mask) => (await run('screenshot', { options: JSON.stringify({ mask }) })).screenshot.data;
  const plain = await shot([]);
  const masked = await shot([cancel]);
  assert.ok(plain !== masked, '基准截图没有遮住取消按钮');
  const results = await run('find', { text: '确认' });
  assert.equal(results.matches.length, 3);
  const [a, b, c] = results.matches.map(text => text.match(/\[ref=(\w+)\]/)[1]);
  assert.ok(await shot([cancel]) === masked, '查找后同一遮罩没有生效');
  const local = await run('observe', { ref: b });
  assert.ok(!local.snapshot.includes('确认甲'));
  const hidden = await call('wait', { ref: cancel, options: '{"state":"hidden","timeout":350}', snapshot: false });
  assert.match(hidden.error, /Timeout/);
  // 上一轮可能已有同名按钮，限定本轮查找时不能把上一轮的编号交回来。
  // 局部查找本身也可能有多项。读完第一项后，后面的项仍必须位于同一区域。
  const scoped = await run('find', { ref: secondRegion, text: '确认', snapshot_options: '{"timeout":1500}' });
  assert.deepEqual(scoped.matches, results.matches.slice(1));
  assert.match((await run('click', { ref: c, options: '{"timeout":1500}' })).snapshot, /点击了确认丙/);
  assert.deepEqual((await run('find', { ref: secondRegion, text: '确认甲' })).matches, []);
  await run('find', { text: '确认' });
  assert.match((await run('click', { ref: a, options: '{"timeout":1500}' })).snapshot, /点击了确认甲/);
  await run('observe', { options: '{"mode":"default"}' });
  assert.match((await run('click', { ref: b, options: '{"timeout":1500}' })).snapshot, /点击了确认乙/);

  // 响应式页面可能先放一份隐藏的控件，后面的同名控件仍可见。
  // 全页和局部等待都要看到它。全部隐藏之后，两个元素仍然留在文档中。
  const region = controls.snapshot.match(/region "进度" \[ref=(\w+)\]/)[1];
  const generating = controls.snapshot.match(/button "生成中" \[ref=(\w+)\]/)[1];
  const wait = (ref, state) => call('wait', {
    ref, text: '生成中', snapshot: false, options: JSON.stringify({ state, timeout: 350 }),
  });
  for (const scope of [undefined, region]) {
    assert.match((await wait(scope, 'hidden')).error, /Timeout/);
    assert.equal((await wait(scope)).error, undefined);
    assert.equal((await wait(scope, 'visible')).error, undefined);
  }
  const finished = await run('click', { ref: generating });
  assert.ok(finished.snapshot.includes('region "进度" [ref=' + region + ']'));
  assert.equal((await wait(region, 'hidden')).error, undefined);
  assert.match((await wait(region, 'visible')).error, /Timeout/);
  assert.equal((await wait(region, 'attached')).error, undefined);
  assert.match((await wait(region, 'detached')).error, /Timeout/);

  // 遮罩失效时不能交付未遮挡的图片。换掉的只是输入框，另一个仍有效的遮罩不能掩盖错误。
  const form = await run('goto', { url: site.url + 'mask' });
  const textbox = snapshot => snapshot.match(/textbox [^\n]*?\[ref=(\w+)\]/)[1];
  const field = textbox(form.snapshot);
  const redraw = form.snapshot.match(/button "重绘" \[ref=(\w+)\]/)[1];
  await run('click', { ref: redraw, snapshot: false });
  // 旧引用无法定位时，不能把局部查找交付成有效的空列表。
  const missing = await call('find', { ref: field, text: '重绘' });
  assert.ok(missing.error.includes(field));
  assert.equal(missing.result.execution, 'not_executed');
  assert.equal(missing.result.matches, undefined);
  const stale = await call('screenshot', { options: JSON.stringify({ mask: [redraw, field] }) });
  assert.match(stale.error, /遮罩.*observe/);
  assert.equal(stale.result.execution, 'not_executed');
  assert.ok(!stale.result.screenshot);
  const fresh = textbox((await run('observe')).snapshot);
  assert.notEqual(fresh, field);
  assert.ok(await shot([fresh]) !== await shot([]));

  // 同一条 scroll 经过正式 Worker 和 Chrome。检查网页收到的滚轮事件和页面
  // 实际滚动的 CSS 像素，避免把不同屏幕缩放下的 wheel.deltaY 当成位移。
  const scrollUntil = async (params, count, visible) => {
    await run('scroll', { ...params, snapshot: false });
    const expectText = text => run('wait', { text, options: '{"timeout":2000}', snapshot: false });
    await expectText('滚轮事件 ' + count);
    await expectText(visible);
  };
  await run('goto', { url: site.url + 'scroll?page' });
  const height = (await run('inspect', { include: ['geometry'] })).viewport.height;
  await scrollUntil({}, 1, '页面 ' + height);
  const comments = await run('goto', { url: site.url + 'scroll' });
  const list = comments.snapshot.match(/region "评论" \[ref=(\w+)\]/)[1];
  await scrollUntil({ ref: list }, 1, '评论 7 至 评论 12，横向 0');
  // 鼠标也可以指向评论本身。滚动的仍是它所在的列表，不以单条评论高度翻页。
  const item = comments.snapshot.match(/article "第9条" \[ref=(\w+)\]/)[1];
  await scrollUntil({ ref: item }, 2, '评论 13 至 评论 18，横向 0');
  await scrollUntil({ ref: list, dy: -30 }, 3, '评论 12 至 评论 17，横向 0');
  await scrollUntil({ ref: list, dx: 40, dy: 0 }, 4, '评论 12 至 评论 17，横向 40');
  const { scroll } = await run('inspect', { ref: list, include: ['scroll'] });
  assert.equal(scroll.target.y, 330);
  assert.equal(scroll.page.y, 0);

  // 外层只露出四行。悬停时目标被移除的另一种情况没有可测量的区域，
  // 不能改成滚动整个窗口。
  const clipped = await run('goto', { url: site.url + 'scroll?clip' });
  const panel = clipped.snapshot.match(/region "评论" \[ref=(\w+)\]/)[1];
  await scrollUntil({ ref: panel }, 1, '评论 5 至 评论 8，横向 0');
  const disappearing = clipped.snapshot.match(/button "移除滚动目标" \[ref=(\w+)\]/)[1];
  const removed = await call('scroll', { ref: disappearing });
  assert.match(removed.error, /未发送滚轮事件/);
  assert.match((await run('observe', { view: 'text' })).text, /滚轮事件 1/);
  console.log('lazy startup, find, scoped observe, wait, multi-tab screenshots, scroll OK');
} finally {
  await close();
}
