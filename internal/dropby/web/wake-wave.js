'use strict';

// 按成员所在地的一天取样。跨夜时段的后半段仍归前一天的星期规则。
// 与 wakeup.go 的 betterWindow 一致，先比较限定的星期数，再比较整个时段的长度。
function wakeDate(rhythm, now) {
  return new Intl.DateTimeFormat('sv-SE', { timeZone: rhythm.timezone }).format(now);
}
function wakeDay(rhythm, now = new Date()) {
  const date = wakeDate(rhythm, now);
  const weekday = new Date(date + 'T00:00:00Z').getUTCDay() || 7;
  const previousDay = weekday === 1 ? 7 : weekday-1;
  const minutes = clock => {
    const [h,m] = clock.split(':').map(Number);
    return h*60 + m;
  };
  const windows = (rhythm.windows || []).map(w => {
    const start = minutes(w.start), end = minutes(w.end);
    return {start, end, days:w.weekdays, mean:w.mean_minutes,
      duration:end > start ? end-start : 1440-start+end};
  }).sort((a,b) => (a.days?.length || 7) - (b.days?.length || 7) ||
    a.duration-b.duration || a.mean-b.mean);

  // 每一条声纹覆盖一小段时间。按重叠分钟数加权，避免窄窗口恰好落在采样点之间。
  const levels = new Array(64).fill(0);
  const minutesPerBar = 1440 / levels.length;
  for (let minute=0; minute<1440; minute++) {
    const current = windows.find(w => {
      const overnight = w.end <= w.start;
      const yesterday = overnight && minute < w.end;
      if (!yesterday && (minute < w.start || (!overnight && minute >= w.end))) return false;
      return !w.days?.length || w.days.includes(yesterday ? previousDay : weekday);
    });
    if (!current?.mean) continue;
    // 单调映射任意平均间隔。低频仍有微弱起伏，高频逐渐趋于饱满。
    const strength = 1 / (1 + (current.mean/140)**1.45);
    const index = Math.floor(minute / minutesPerBar);
    const count = Math.ceil((index+1)*minutesPerBar) - Math.ceil(index*minutesPerBar);
    levels[index] += strength / count;
  }
  return {date, levels};
}

// 把局部起伏固定在成员和日期上。配置修改只改变对应时段的强度，重开面板不会重新抽样。
function wakeBars(id, day) {
  let seed = 2166136261;
  for (const c of id+day.date) seed = Math.imul(seed ^ c.charCodeAt(0),16777619);
  const random = () => ((seed = (Math.imul(seed,1664525)+1013904223) >>> 0) / 4294967296);
  const phase = random()*Math.PI*2;
  return day.levels.map((level,i) => {
    const a = random(), k = level * (1 + .17*Math.sin(i*.48+phase) + .08*Math.cos(i*.9+phase));
    return {height:k*(18+16*a), k, color:'hsl('+(188-19*a)+' 54% '+Math.max(32,74-40*k-6*a)+'%)'};
  });
}

class WakeWave extends HTMLElement {
  connectedCallback() {
    const id = this.dataset.member;
    const rhythm = roomData.wake_rhythms[id];
    const canvas = this.querySelector('canvas'), label = this.querySelector('span');
    const ctx = canvas.getContext('2d');
    const day = wakeDay(rhythm);
    this.dataset.day = day.date;
    const bars = wakeBars(id, day);
    const reduced = matchMedia('(prefers-reduced-motion: reduce)');
    let pointer = -100, visible = false;
    const draw = ms => {
      this.frame = 0;
      const scale = Math.min(2,devicePixelRatio);
      const height = Math.round(108*scale);
      const width = Math.round(canvas.clientWidth * scale);
      if (canvas.width !== width || canvas.height !== height) {
        canvas.width = width;
        canvas.height = height;
      }
      ctx.setTransform(width/360,0,0,canvas.height/108,0,0);
      ctx.clearRect(0,0,360,108);
      ctx.lineCap = 'round';
      ctx.lineWidth = 3.3;
      bars.forEach(({height,k,color},i) => {
        const x = (i+.5)*360/bars.length;
        const focus = Math.exp(-((x-pointer)**2)/700);
        const h = height + (reduced.matches ? 0 : 3*k*(Math.sin(ms*.00084+i)+focus));
        ctx.strokeStyle = color;
        ctx.globalAlpha = .84+.15*focus;
        ctx.beginPath();
        ctx.moveTo(x,53-h);
        ctx.lineTo(x,53+h+.02);
        ctx.stroke();
      });
      if (!reduced.matches) schedule();
    };
    const schedule = () => {
      if (visible && !this.frame) this.frame = requestAnimationFrame(draw);
    };
    // 群聊中仅为滚动到可见区域的成员播放。关闭面板后释放观察器和动画。
    this.observer = new IntersectionObserver(([entry]) => {
      visible = entry.isIntersecting;
      schedule();
    });
    this.observer.observe(this);
    this.resize = new ResizeObserver(schedule);
    this.resize.observe(canvas);
    reduced.onchange = schedule;
    this.motion = reduced;
    this.onpointermove = this.onpointerdown = e => {
      const rect = canvas.getBoundingClientRect();
      pointer = Math.min(360,Math.max(0,(e.clientX-rect.left)*360/rect.width));
      label.style.left = 'clamp(24px,'+pointer/3.6+'%,100% - 24px)';
      const period = [5,8,12,17,19].filter(hour=>pointer>=hour*15).length;
      label.textContent = ['凌晨','清晨','上午','午后','傍晚','夜间'][period];
      label.classList.add('visible');
      schedule();
    };
    this.onpointerleave = this.onpointercancel = () => {
      pointer = -100;
      label.classList.remove('visible');
      schedule();
    };
    this.onpointerup = e => { if (e.pointerType !== 'mouse') this.onpointerleave(); };
  }
  disconnectedCallback() {
    cancelAnimationFrame(this.frame);
    this.frame = 0;
    this.observer.disconnect();
    this.resize.disconnect();
    this.motion.onchange = null;
  }
}
customElements.define('wake-wave', WakeWave);
