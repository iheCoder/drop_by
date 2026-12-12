// 扩展不会把所有网站弹出的新窗口交给客户端。模拟已分配弹窗的两种到达顺序。
import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { trackTabs } from '../tabs.mjs';

const page = (url) => Object.assign(new EventEmitter(), { url: () => url, isClosed: () => false });
const origin = page('origin');
const created = page('created');
const context = new EventEmitter();
context.pages = () => [origin];
const tabs = trackTabs(context);
const popup = page('popup');
context.newPage = async () => {
  context.emit('page', created);
  context.emit('page', popup);
  origin.emit('popup', popup);
  return created;
};
const id = await tabs.create({});
assert.equal(tabs.get(id), created);
assert.equal(tabs.get(tabs.initial), origin);
assert.equal(tabs.inventory().length, 3);
assert.equal(tabs.inventory().find(t => t.url === 'popup').opener, tabs.initial);
created.emit('close');
assert.equal(tabs.get(id), undefined);
context.emit('page', page('delayed'));
assert.equal(tabs.get(id), undefined);
assert.equal(tabs.get(tabs.initial), origin);

// 清单按需读取，普通操作只看新出现或刚被关闭的页面。即使弹窗关系晚于
// 第一份回执到达，下一次仍可认出来源，且不会永久重复发送这些变化。
const start = tabs.changes();
assert.deepEqual(start.changed_tabs.map(t => t.url), ['popup', 'delayed']);
assert.equal(start.changed_tabs[0].opener, tabs.initial);
assert.deepEqual(start.closed_tabs, [id]);
assert.deepEqual(tabs.changes(), {});
const late = page('late');
context.emit('page', late);
const firstSeen = tabs.changes().changed_tabs[0];
assert.equal(firstSeen.opener, undefined);
origin.emit('popup', late);
assert.deepEqual(tabs.changes().changed_tabs, [{ ...firstSeen, opener: tabs.initial, source: 'popup' }]);
assert.deepEqual(tabs.changes(), {});

// 初始标签组里即使有很多旧页面，第一条普通操作也不枚举它们。
const restored = new EventEmitter();
restored.pages = () => Array.from({ length: 100 }, (_, i) => page('old-' + i));
const group = trackTabs(restored);
assert.deepEqual(group.changes(), {});
assert.equal(group.inventory().length, 100);
for (let i = 0; i < 100; i++) {
  restored.emit('page', page('new-' + i));
  assert.equal(group.changes().changed_tabs.length, 1);
}
assert.equal(group.inventory().length, 200);
