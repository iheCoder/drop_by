// 只有明确引用此脚本的网页才会接入应用存档。原始 HTML 与下载内容保持一致。
(() => {
  'use strict';
  const params = new URLSearchParams(location.search);
  const endpoint = location.pathname.replace(/\/preview$/, '/app');
  const id = decodeURIComponent(location.pathname.split('/').at(-2));
  const room = params.get('room') || '', instance = params.get('instance') || '';
  let version = Number(params.get('version')), actor, initial;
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
    return data;
  }
  // 只追踪尚未交付的读取。新结果使同一路径、祖先和子项的旧响应过期，
  // 却不代表用户已经看过整个父对象，所以这里的最低版本与保存依据分开。
  const reading = new Set();
  function invalidateReads(path, revision) {
    for (const pending of reading) {
      const [shorter, longer] = path.length <= pending.path.length ? [path, pending.path] : [pending.path, path];
      if (shorter.every((key, i) => key === longer[i])) pending.minimum = Math.max(pending.minimum, revision);
    }
  }

  // 从未单独读过的字段沿用最初的依据。读取或替换父对象也覆盖它的子树，
  // 反过来只动一个子项不代表读过整个对象。按键数组编码，保留点号和空键。
  const revisions = new Map();
  function observe(path, revision) {
    invalidateReads(path, revision);
    initial = Math.min(initial ?? revision, revision);
    const key = JSON.stringify(path);
    if (revision <= (revisions.get(key) ?? -1)) return;
    if (!path.length) {
      // 全量刷新后旧的局部记录不再需要。保留比这个回包更新的读写结果。
      for (const [k,rev] of revisions) if (rev <= revision) revisions.delete(k);
    }
    revisions.set(key, revision);
  }
  function baseFor(path) {
    let base = initial;
    for (let n = 0; n <= path.length; n++) {
      base = Math.max(base, revisions.get(JSON.stringify(path.slice(0,n))) ?? 0);
    }
    return base;
  }
  // 不把已过期的值交给 get、read 或订阅回调。只补读原路径，不刷新其他字段，
  // 也不在 SDK 中拼接可能属于不同版本的父对象和子项。
  async function readCurrent(path, deliver, subscription) {
    const pending = {path:keys(path), minimum:0};
    reading.add(pending);
    try {
      for (;;) {
        const item = await request({op:'read', path:pending.path});
        if (subscription && !subscriptions.has(subscription)) return;
        if (item.revision < pending.minimum) continue;
        observe(pending.path, item.revision);
        return deliver(item);
      }
    } finally {
      reading.delete(pending);
    }
  }
  // 只有调用者自带的操作号会用于重试。请求没送达时服务器没有回执，
  // 因此在拿到明确结果前，页面还要保留最初那次提交的自动依据。
  const pendingWrites = new Map();
  async function write(payload, options = {}) {
    const patch = payload.op === 'patch';
    const base = options.base ?? undefined;
    if (patch && initial === undefined && base === undefined) {
      const item = await request({op:'read',path:[]});
      initial ??= item.revision;
    } else if (!version) await request({op:'read',path:[]});

    // 普通动作由服务器在最新存档上运行。只有直接修改才需要逐项推导依据。
    const requestId = options.requestId || crypto.randomUUID();
    const retry = pendingWrites.get(requestId);
    const automatic = patch && base === undefined;
    if (retry && (!automatic || retry.changes !== JSON.stringify(payload.changes))) {
      throw Object.assign(new Error('操作号已用于不同请求'), {status:400});
    }
    const bases = retry?.bases ?? (automatic ? payload.changes.map(c => baseFor(c.path)) : undefined);
    if (automatic && options.requestId && !retry) {
      pendingWrites.set(requestId, {changes:JSON.stringify(payload.changes), bases});
    }
    let data;
    try {
      data = await request({...payload, base, auto_bases:bases, request_id:requestId});
    } catch (error) {
      // 内嵌页的网络错误由聊天页转成 503，和直接请求断网一样保留依据。
      if (error.status >= 400 && error.status < 500) pendingWrites.delete(requestId);
      throw error;
    }
    pendingWrites.delete(requestId);
    if (patch) {
      initial ??= base;
      for (const c of payload.changes) observe(c.path, data.revision);
    } else {
      // 动作回执只交付 result，不推进其他写入的依据，但旧读取不能让刚修改的值倒退。
      for (const c of data.value?.changes || []) invalidateReads(c.path ?? [], data.revision);
    }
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
          await readCurrent(path, item => {
            if (item.revision <= seen) return;
            seen = item.revision;
            callback(item.found ? item.value : undefined, item);
          }, load);
        }
      } catch (error) { if (subscriptions.has(load)) onError(error); }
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
    identity: async () => actor || (await request({op:'read',path:[]})).actor,
    state:{
      read: path => readCurrent(path, item => item),
      get: path => readCurrent(path, item => item.found ? item.value : undefined),
      subscribe, patch,
      instances: async () => (await request({op:'instances'})).value,
      at: async (target, path) => {
        const item = await request({op:'at', target, path:keys(path)});
        return item.found ? item.value : undefined;
      },
      history: async (after = 0) => (await request({op:'history', after})).value,
      set: (path, value, options) => patch([{path, value}], options),
      remove: (path, options) => patch([{path, remove:true}], options)
    }
  };
})();
