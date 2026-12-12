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
