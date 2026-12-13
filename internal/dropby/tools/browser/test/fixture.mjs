import { createServer } from 'node:http';
import { once } from 'node:events';
import { randomUUID } from 'node:crypto';

// 在正式浏览器里也只提交本地测试数据。两个本机主机名代表不同站点，实际加载 iframe 和重定向。
export async function startFixture({ reply } = {}) {
  const key = randomUUID();
  const cookie = 'dropby_lab_' + key + '=test';
  const listen = async (handler) => {
    const server = createServer((req, res) => {
      const url = new URL(req.url, 'http://127.0.0.1');
      res.setHeader('Content-Type', 'text/html; charset=utf-8');
      res.setHeader('Cache-Control', 'no-store');
      handler(req, res, url);
    });
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    return { url: 'http://127.0.0.1:' + server.address().port, server };
  };
  const received = [];
  const other = await listen((req, res, url) => {
    received.push(url.pathname);
    res.end('<button>查看账单（模拟）</button>');
  });
  other.url = other.url.replace('127.0.0.1', 'localhost');
  const home = await listen((req, res, url) => {
    // 文档可读，图片一直未结束，稳定复现浏览器等待 load 超时。
    if (url.pathname === '/slow') return res.end('<title>部分加载</title><h1>已经可读</h1><img src="/pending-image">');
    if (url.pathname === '/pending-image') return;
    if (url.pathname === '/redirect') {
      res.writeHead(302, { Location: other.url + '/detail' }).end();
      return;
    }
    // 每轮答案由实验启动方随机生成。初始 HTML 和模型任务都不包含原文。
    if (url.pathname === '/reply') {
      res.setHeader('Content-Type', 'text/plain; charset=utf-8');
      res.end(reply ?? '回复原文 ' + url.searchParams.get('q'));
      return;
    }
    // 仅在隔离浏览器的原始页建立测试登录态，后接入的两个客户端都没有访问登录入口。
    if (url.pathname === '/login/' + key) res.setHeader('Set-Cookie', cookie + '; HttpOnly; SameSite=Lax; Path=/');
    const loggedIn = req.headers.cookie?.split('; ').includes(cookie);
    res.end(`<!doctype html><meta charset="utf-8"><title>Drop By · 实验页</title>
      <style>body{font:20px system-ui;margin:36px}#comments{overflow:auto;height:130px;border:1px solid}p{margin:15px}</style>
      <h1>Drop By · 浏览器实验</h1>
      <output>${loggedIn ? '已登录' : '未登录'}</output>
      <form><input name="q" aria-label="站内搜索"><button>搜索</button></form>
      <main></main>
      <a href="/redirect">跨来源跳转</a>
      <iframe title="跨来源组件" src="${other.url}/embed"></iframe>
      <script>
        const q = new URL(location).searchParams.get('q');
        if (q) {
          const link = document.createElement('a');
          link.href = '#comments';
          link.textContent = '查看结果 ' + q;
          document.querySelector('main').appendChild(link);
          link.onclick = () => {
            const list = document.createElement('section');
            list.id = 'comments';
            list.setAttribute('aria-label','评论区，滚动查看更多');
            list.innerHTML = '<p>一楼</p><p>二楼</p><p>三楼</p><p>四楼</p><p>五楼</p>';
            list.onscroll = () => {
              if (list.scrollTop + list.clientHeight < list.scrollHeight - 1) return;
              list.onscroll = null;
              const button = document.createElement('button');
              button.textContent = '展开回复';
              button.onclick = async () => {
                const response = await fetch('/reply?q=' + encodeURIComponent(q));
                button.replaceWith(await response.text());
              };
              list.appendChild(button);
            };
            link.replaceWith(list);
          };
        }
      </script>`);
  });
  return {
    received,
    home: home.url,
    other: other.url,
    login: home.url + '/login/' + key,
    close: () =>
      [home, other].forEach(({ server }) => {
        server.close();
        server.closeAllConnections();
      }),
  };
}
