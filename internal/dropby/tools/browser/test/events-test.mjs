// 受控请求的响应头和结束时刻可以跨过多次观察。不能在请求还没结束时
// 卡住去等正文，也不能把超出保留范围的历史当作“没有事件”。
import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { eventJournal } from '../events.mjs';

const page = Object.assign(new EventEmitter(), {
  frames: () => [], exposeBinding: async () => {}, addInitScript: async () => {},
});
const tabs = { get: id => id === 'p' ? page : undefined };
const journal = eventJournal(tabs, 3);
await journal.begin(page, 'p', 'submit');
const request = { url: () => '/task', method: () => 'POST', resourceType: () => 'fetch' };
page.emit('request', request);
const inspect = () => journal.list({ since: 'submit' });
const [pending] = (await inspect()).events;
assert.equal(pending.state, 'pending');
let reads = 0;
page.emit('response', {
  request: () => request, status: () => 202, headers: () => ({}),
  body() { reads++; return Buffer.from('{"task":"started"}'); },
});
assert.equal((await inspect()).events[0].state, 'response');
assert.ok((await journal.inspectEvent({ event: pending.event, body: true })).body_error);
assert.equal(reads, 0);
page.emit('requestfinished', request);
assert.equal((await journal.inspectEvent({ event: pending.event, body: true })).body, '{"task":"started"}');
assert.equal(reads, 1);
for (let i = 0; i < 3; ++i) page.emit('pageerror', new Error('error ' + i));
const result = await inspect();
assert.equal(result.coverage.incomplete, true);
assert.equal(result.total, 3);
assert.ok(!result.events[0].stack && result.archive.events[0].stack);
await assert.rejects(journal.inspectEvent({ event: pending.event }), /不在/);
await assert.rejects(eventJournal(tabs).list({ since: 'submit' }), /起点/);
// 开始请求的记录已被挤出后，查询从新操作算起，仍要标出迟到响应造成的缺口。
const slow = { ...request, url: () => '/slow' };
page.emit('request', slow);
for (let i = 0; i < 3; ++i) page.emit('pageerror', new Error('later ' + i));
await journal.begin(page, 'p', 'later');
const sinceLater = () => journal.list({ since: 'later', kind: ['network'] });
assert.equal((await sinceLater()).coverage.incomplete, false);
page.emit('requestfinished', slow);
assert.equal((await sinceLater()).coverage.incomplete, true);
console.log('pending response, retained events and connection boundaries OK');

// 整个标签页未能建立监听时，不能因为另一次操作开始就声称页面已恢复。
const unavailable = Object.assign(new EventEmitter(), {
  exposeBinding: async () => { throw new Error('binding failed'); },
});
const noDOM = eventJournal({ get: () => unavailable });
await noDOM.begin(unavailable, 'p', 'first');
await noDOM.begin(unavailable, 'p', 'second');
assert.equal((await noDOM.list({ since: 'second' })).coverage.change_error, 'binding failed');
assert.equal((await noDOM.list({ since: 'second', kind: ['console'] })).coverage.incomplete, false);

// 一批事件可能多于默认一页。成员查询仍然能翻页，等待游标不能丢掉第 31 条。
const many = eventJournal(tabs);
await many.begin(page, 'p', 'many');
const cursor = many.mark('p');
for (let i = 0; i < 31; i++) page.emit('pageerror', new Error('message ' + i));
const firstPage = await many.list({ since: 'many' });
assert.equal(firstPage.events.length, 30);
assert.equal(firstPage.has_more, true);
const lastPage = await many.list({ since: 'many', offset: firstPage.next_offset });
assert.equal(lastPage.events[0].message, 'message 30');
const all = await many.list({ detail: true }, 'p', cursor);
assert.equal(all.events.length, 31);
assert.equal(all.events.at(-1).event, lastPage.events[0].event);
