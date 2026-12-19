// 只有测试进程知道两张卡片的真值。页面只在异步请求完成后往画布绘制，DOM 不含编号和图案。
import { randomInt } from 'node:crypto';
import { once } from 'node:events';
import { createServer } from 'node:http';

export async function startVisualFixture() {
  const cards = ['甲', '乙'].map((name) => ({
    name,
    number: String(randomInt(100000, 1000000)),
    shape: ['圆形', '三角形', '方形'][randomInt(3)],
    color: ['红', '蓝', '绿'][randomInt(3)],
  }));
  const server = createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    res.setHeader('Cache-Control', 'no-store');
    if (url.pathname === '/draw') {
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify(cards[Number(url.searchParams.get('card'))]));
      return;
    }
    res.setHeader('Content-Type', 'text/html;charset=utf-8');
    if (url.pathname === '/scroll') {
      // 内层一次只显示六条评论，外层也能滚动。分别记录收到的滚轮和实际滚动后
      // 可读的行号，避免把派发事件当成页面已经移动。
      res.end(`<!doctype html><title>滚动</title>
        <style>body{height:500vh}section{width:320px;height:180px;overflow:auto;border:2px solid}
        section::-webkit-scrollbar{display:none}article{height:30px;width:600px}</style>
        <div><section aria-label="评论"></section></div>
        <button style="position:fixed;right:0;top:0" onmousemove="this.remove()">移除滚动目标</button>
        <output id="wheel"></output><output id="visible"></output>
        <script>
          const list=document.querySelector('section');
          if(location.search==='?page') list.hidden=true;
          if(location.search==='?clip') list.parentElement.style.cssText='overflow:clip;height:122px';
          list.innerHTML=Array.from({length:100},(_,i)=>'<article aria-label="第'+(i+1)+'条">评论 '+(i+1)+'</article>').join('');
          let count=0;
          document.onwheel=()=>document.querySelector('#wheel').textContent='滚轮事件 '+(++count);
          window.onscroll=()=>document.querySelector('#visible').textContent='页面 '+window.scrollY;
          list.onscroll=()=>{
            const top=list.getBoundingClientRect().top+list.clientTop;
            const bottom=Math.min(top+list.clientHeight,list.parentElement.getBoundingClientRect().bottom);
            const rows=[...list.children].filter(row=>{
              const box=row.getBoundingClientRect();
              return box.top>=top && box.bottom<=bottom;
            });
            document.querySelector('#visible').textContent=rows[0].innerText+' 至 '+rows.at(-1).innerText+'，横向 '+list.scrollLeft;
          };
        </script>`);
      return;
    }
    if (url.pathname === '/mask') {
      // 模拟组件重绘。框内文字及布局不变，旧节点已经脱离页面。
      res.end(`<!doctype html><input value="sample draft"><button onclick="const field=document.querySelector('input'); field.replaceWith(field.cloneNode(true))">重绘</button>`);
      return;
    }
    if (url.pathname === '/refs') {
      res.end(`<!doctype html><title>查找</title><section aria-label="甲"><button>确认甲</button></section>
      <section aria-label="乙"><button>确认乙</button><button>确认丙</button></section>
      <button>取消</button><output></output>
      <section aria-label="进度">任务进度<button hidden>生成中</button><button onclick="this.hidden=true">生成中</button></section>
      <script>document.onclick=e=>document.querySelector('output').textContent='点击了'+e.target.textContent</script>`);
      return;
    }
    if (url.pathname != '/card') {
      res.end(`<!doctype html><title>画廊</title><h1>两张画卡</h1>
      <p>打开画卡，选择显影以查看图案。</p>
      <a target="_blank" href="/card?card=0">甲卡</a>
      <a target="_blank" href="/card?card=1">乙卡</a>`);
      return;
    }
    const card = cards[Number(url.searchParams.get('card'))];
    res.end(`<!doctype html><title>${card.name}卡</title>
    <style>body{font:20px system-ui;margin:28px}canvas{display:block;margin:20px 0}button{font:inherit}</style>
    <h1>${card.name}卡</h1><button>显影</button><output></output>
    <canvas aria-label="画卡" role="img" width="510" height="170"></canvas>
    <script>
      document.querySelector('button').onclick=async()=>{
        const status=document.querySelector('output');
        status.textContent='显影中';
        const data=await fetch('/draw'+location.search).then(r=>r.json());
        const ctx=document.querySelector('canvas').getContext('2d');
        ctx.fillStyle='#f1f5fa';ctx.fillRect(0,0,510,170);
        ctx.fillStyle={红:'#dc2626',蓝:'#2259ed',绿:'#15803d'}[data.color];
        ctx.beginPath();
        if(data.shape==='圆形')ctx.arc(90,85,53,0,2*Math.PI);
        if(data.shape==='方形')ctx.rect(40,35,100,100);
        if(data.shape==='三角形'){ctx.moveTo(90,25);ctx.lineTo(150,140);ctx.lineTo(30,140);ctx.closePath()}
        ctx.fill();ctx.fillStyle='#101521';ctx.font='bold 76px monospace';ctx.fillText(data.number,190,111);
        status.textContent='已显影';
      }
    </script>`);
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return {
    url: 'http://127.0.0.1:' + server.address().port + '/',
    cards,
    close() {
      server.close();
      server.closeAllConnections();
    },
  };
}
