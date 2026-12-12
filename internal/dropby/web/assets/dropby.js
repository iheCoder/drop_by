// 只有明确引用此脚本的网页才会接入应用存档。原始 HTML 与下载内容保持一致。
(() => {
  'use strict';
  const params = new URLSearchParams(location.search);
  const endpoint = location.pathname.replace(/\/preview$/, '/app');
  const room = params.get('room') || '', version = Number(params.get('version'));
  const instance = params.get('instance') || '';
  const keys = path => Array.isArray(path) ? path.map(String) : path ? path.split('.') : [];
  let revision, actor;
  async function request(payload) {
    const body = JSON.stringify({room, version, instance, ...payload});
    const response = await fetch(endpoint, {
      method: 'POST', headers: {'Content-Type': 'application/json'}, body,
      keepalive: new Blob([body]).size < 64000
    });
    const data = await response.json();
    if (!response.ok) throw Object.assign(new Error(data.error), {status: response.status});
    actor = data.actor;
    revision = Math.max(revision ?? 0, data.revision);
    return data;
  }
  const read = path => request({op:'read', path:keys(path)});
  // 一次 patch 中的多项修改共同成功或失败。调用方可显式使用自己读到的 revision。
  async function patch(changes, options = {}) {
    if (revision === undefined && options.base === undefined) await read([]);
    return request({op:'patch', base:options.base ?? revision,
      changes:changes.map(c => ({...c, path:keys(c.path)}))});
  }
  window.dropby = {
    instance,
    identity: async () => actor || (await read([])).actor,
    state:{
      read,
      get: async path => {
        const item = await read(path);
        return item.found ? item.value : undefined;
      },
      set: (path, value, options) => patch([{path, value}], options),
      remove: (path, options) => patch([{path, remove:true}], options),
      patch
    }
  };
})();
