// 只有明确引用此脚本的网页才会接入应用存档。原始 HTML 与下载内容保持一致。
(() => {
  'use strict';
  const params = new URLSearchParams(location.search);
  const endpoint = location.pathname.replace(/\/preview$/, '/app');
  const id = decodeURIComponent(location.pathname.split('/').at(-2));
  const room = params.get('room') || '', instance = params.get('instance') || '';
  let version = Number(params.get('version')), revision, actor;
  const keys = path => Array.isArray(path) ? path.map(String) : path ? path.split('.') : [];
  const subscriptions = new Set();
  // 聊天中的网页没有宿主的同源权限。每次操作使用独立的回复通道，地址由
  // 聊天页根据当前消息确定。网页仍然使用相同的 dropby 接口和错误处理。
  const inline = params.get('inline') === '1' && window.parent !== window;
  function inlineRequest(payload) {
    const {port1, port2} = new MessageChannel();
    return new Promise(resolve => {
      port1.onmessage = event => { port1.close(); resolve(event.data); };
      parent.postMessage({type:'dropby-request', payload}, '*', [port2]);
    });
  }
  async function directRequest(payload) {
    const body = JSON.stringify({room, version, instance, ...payload});
    const response = await fetch(endpoint, {
      method: 'POST', headers: {'Content-Type': 'application/json'}, body,
      keepalive: new Blob([body]).size < 64000
    });
    return {status:response.status, data:await response.json()};
  }
  async function request(payload) {
    const {status,data} = await (inline ? inlineRequest(payload) : directRequest(payload));
    if (status >= 400) {
      if (status === 409) refresh();
      throw Object.assign(new Error(data.error), {status});
    }
    actor = data.actor;
    version ||= data.version;
    if (!['instances','at','history'].includes(payload.op)) revision = Math.max(revision ?? 0, data.revision);
    return data;
  }
  const read = path => request({op:'read', path:keys(path)});
  async function write(payload, options = {}) {
    if (!version || (revision === undefined && options.base === undefined)) await read([]);
    const data = await request({...payload, base:options.base ?? (payload.op === 'patch' ? revision : undefined),
      request_id:options.requestId || crypto.randomUUID()});
    refresh();
    return data;
  }
  // 一次 patch 中的多项修改共同成功或失败。调用方可显式使用自己读到的 revision。
  function patch(changes, options) {
    return write({op:'patch', changes:changes.map(c => {
      if (c.path == null) throw new Error('每项修改需要 path，整个存档请用 []');
      return {...c, path:keys(c.path)};
    })}, options);
  }
  // 通知不带状态。首次订阅、重连和收到通知都走同一条读取路径。
  // 如果读取过程中再次收到通知，必须再读一次，且不得用旧回包覆盖新进度。
  function refresh(key) {
    if (key?.id && (key.id !== id || (room && key.room !== room) || key.instance !== instance)) return;
    subscriptions.forEach(load => load());
  }
  function subscribe(path, callback, onError = console.error) {
    let busy = false, pending = false, seen = -1;
    async function load() {
      pending = true;
      if (busy) return;
      busy = true;
      try {
        while (pending && subscriptions.has(load)) {
          pending = false;
          const item = await read(path);
          if (!subscriptions.has(load) || item.revision <= seen) continue;
          seen = item.revision;
          callback(item.found ? item.value : undefined, item);
        }
      } catch (error) { onError(error); }
      finally { busy = false; if (pending && subscriptions.has(load)) load(); }
    }
    subscriptions.add(load);
    load();
    return () => subscriptions.delete(load);
  }
  // 阅读器已连接事件流，复用它以免占用额外的浏览器连接。独立标签页自行连接。
  if (inline) {
    window.addEventListener('message', event => {
      if (event.source === parent && event.data === 'dropby-sync') refresh();
    });
  } else if (window.parent !== window && window.frameElement?.classList.contains('artifact-preview')) {
    window.addEventListener('dropby-sync', e => refresh(e.detail));
  } else {
    const events = new EventSource('/api/events');
    events.addEventListener('ready', () => refresh());
    events.addEventListener('app-state', e => refresh(JSON.parse(e.data)));
  }
  window.addEventListener('pageshow', () => refresh());
  window.addEventListener('online', () => refresh());
  window.dropby = {
    instance,
    describe: async () => (await request({op:'describe'})).value,
    invoke: async (action, args = {}, options) =>
      (await write({op:'invoke', action, args}, options)).value.result,
    identity: async () => actor || (await read([])).actor,
    state:{
      read, subscribe, patch,
      instances: async () => (await request({op:'instances'})).value,
      at: async (target, path) => {
        const item = await request({op:'at', target, path:keys(path)});
        return item.found ? item.value : undefined;
      },
      history: async (after = 0) => (await request({op:'history', after})).value,
      get: async path => {
        const item = await read(path);
        return item.found ? item.value : undefined;
      },
      set: (path, value, options) => patch([{path, value}], options),
      remove: (path, options) => patch([{path, remove:true}], options)
    }
  };
})();
