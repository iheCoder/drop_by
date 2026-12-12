'use strict';

// 搜索结果带的是原文片段，不是输入的拼音或近音字。服务端与浏览器对段落、
// 软换行和行内标记的排版不同，忽略空白后再按左右文区分重复出现的同一句。
function searchTextRanges(root, targets) {
  const compact = text => (text || '').replace(/\s/g, '');
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const nodes = [], offsets = [];
  let text = '';
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    // 播放器和链接预览不是原稿。隐藏的重复标题也不能成为不可见的落点。
    if (node.parentElement.closest('[hidden],.media-ui')) continue;
    const data = node.data;
    text += compact(data);
    // Range 的位置和字符串索引都用 UTF-16；表情和跨加粗、链接的短语也可直接定位。
    for (let i = 0; i < data.length; i++) {
      if (/\s/.test(data[i])) continue;
      nodes.push(node);
      offsets.push(i);
    }
  }

  const ranges = [];
  for (const target of targets) {
    const term = compact(target.text), before = compact(target.before), after = compact(target.after);
    if (!term) continue;
    let best = -1, score = -1;
    for (let at = text.indexOf(term); at !== -1; at = text.indexOf(term, at + 1)) {
      let left = 0, right = 0;
      while (left < before.length && text[at-left-1] === before[before.length-left-1]) left++;
      while (right < after.length && text[at+term.length+right] === after[right]) right++;
      // 两段连前后文都一样时，用去除排版空白后的原文位置区分。
      const distance = Math.abs(at - target.offset);
      if (left + right > score || (left + right === score && distance < Math.abs(best - target.offset))) {
        best = at;
        score = left + right;
        if (!distance && score === before.length + after.length) break;
      }
    }
    if (best < 0) continue;
    const last = best + term.length - 1, range = document.createRange();
    range.setStart(nodes[best], offsets[best]);
    range.setEnd(nodes[last], offsets[last] + 1);
    ranges.push(range);
  }
  return ranges;
}

// 只把整条消息或段落移到中央时，长文里的命中仍可能在屏幕外。由内而外滚动，
// 例如先把接龙条目移到名单中间，再将这一行移到聊天窗口中间。
function centerSearchRange(range) {
  for (let el = range.startContainer.parentElement; el; el = el.parentElement) {
    if (el.scrollHeight <= el.clientHeight && el.scrollWidth <= el.clientWidth) continue;
    const style = getComputedStyle(el);
    const rect = range.getClientRects()[0];
    if (!rect) return;
    const box = el.getBoundingClientRect();
    if (/auto|scroll/.test(style.overflowY)) el.scrollTop += rect.top - box.top + (rect.height - el.clientHeight) / 2;
    if (/auto|scroll/.test(style.overflowX)) el.scrollLeft += rect.left - box.left + (rect.width - el.clientWidth) / 2;
  }
}

// 预览与原文各自维护高亮。使用 Range 不改写编辑器的文本节点，也不会生成选句或引用草稿。
function highlightSearchTargets(root, targets, center = true, name = 'search-preview') {
  if (!root || !targets?.length) return;
  const ranges = searchTextRanges(root, targets);
  if (CSS.highlights) {
    if (center || !CSS.highlights.has(name)) CSS.highlights.set(name, new Highlight());
    const marks = CSS.highlights.get(name);
    for (const range of ranges) marks.add(range);
  }
  if (center && ranges.length) centerSearchRange(ranges[0]);
  return ranges[0];
}

// 题目和具体选项同时命中时，读者更需要看到选项。不同字段各自匹配，避免同名标题
// 抢走正文的落点。图片、链接等没有显示文件名时，直接标出对应的缩略图或播放器。
function locateSearchTargets(targets, rootFor) {
  const groups = new Map();
  for (const target of targets) {
    const root = rootFor(target);
    if (!root) continue;
    if (!groups.has(root)) groups.set(root, []);
    groups.get(root).push(target);
  }
  const titleOnly = ([, terms]) => terms.every(t => t.field === 'title');
  const ordered = [...groups].sort((a, b) => titleOnly(a) - titleOnly(b));
  let found;
  for (const [root, terms] of ordered) {
    const range = highlightSearchTargets(root, terms, !found, 'search-match');
    found ||= range;
  }
  // 聊天切换、编辑和刷新都可能替换 DOM。清理本次高亮时不能误删下一次搜索的范围。
  const marks = CSS.highlights?.get('search-match');
  if (marks) setTimeout(() => {
    if (CSS.highlights.get('search-match') === marks) CSS.highlights.delete('search-match');
  }, 5000);
  if (!found && ordered.length) {
    const [root, terms] = ordered[0];
    // 独占一行的网址会被替换成链接预览或播放器，原链接仅作为隐藏的原文保留。
    const link = [...root.querySelectorAll('a[hidden]')].find(a => terms.some(t => a.textContent.includes(t.text)));
    const el = link?.nextElementSibling || root;
    el.scrollIntoView({block:'center', inline:'nearest', behavior:'instant'});
    el.classList.add('search-focus');
    setTimeout(() => el.classList.remove('search-focus'), 2500);
  }
}

function searchLink(root, url) {
  const link = [...root.querySelectorAll('[href]')].find(el => el.getAttribute('href') === url);
  return link?.hidden ? link.nextElementSibling : link;
}

function locateMessageMatch(node, hit, targets) {
  const message = messages.find(m => m.id === hit.id);
  if (targets.some(t => t.field === 'entry')) {
    // 按参与者定位，名单更新或条目折叠都不会使旧序号指向另一个人。
    expandedRelays.add(hit.id);
    if (targets.some(t => t.field === 'entry' && t.key === 'user')) writingRelays.delete(hit.id);
    repaintRelay(message);
  }
  if (targets.some(t => t.field === 'reveal' || (t.field === 'url' && searchLink(node, t.key)?.closest('.reveal-content')))) {
    node.querySelector('[data-reveal][aria-expanded="false"]')?.click();
    // 完成展开后才能计算答案在长消息里的真实高度。
    node.querySelector('.reveal-fold')?.getAnimations().forEach(animation => animation.finish());
  }
  const body = node.querySelector('.relay-title, .message-bubble > .markdown:not(.media-attachment)') || node;
  locateSearchTargets(targets, ({field, key}) => {
    switch (field) {
      case 'option': return node.querySelectorAll('.poll-label')[Number(key)];
      case 'entry': return [...node.querySelectorAll('.relay-line')].find(el => el.dataset.actor === key)?.querySelector('p');
      case 'reveal': return node.querySelector('.reveal-content, .poll-reveal');
      case 'choice': return node.querySelectorAll('.question-option')[Number(key)];
      case 'question': return node.querySelector('.question-text') || body;
      case 'quote': {
        const quote = node.querySelector('.artifact-quote');
        quote?.classList.add('search-expanded');
        return quote;
      }
      case 'attachment': {
        const image = [...node.querySelectorAll('[data-image-name]')].find(el => el.dataset.imageName === key);
        const index = message.media?.findIndex(file => file.name === key);
        return image || node.querySelectorAll('.media-attachment')[index];
      }
      case 'url': return searchLink(node, key);
      default: return body;
    }
  });
}

function locateArtifactMatch(targets) {
  const article = $('artifact-quote-text').querySelector('.markdown');
  locateSearchTargets(targets, ({field, key}) => {
    if (field === 'title') return $('story-heading');
    if (field === 'url') return searchLink(article, key);
    return article;
  });
}

async function openSearchHit(hit, trigger = $('chat-search')) {
  // 消息和阅读器各有自己的异步加载。每次正式打开都使上次搜索的
  // 两类请求失效，防止慢消息盖住朋友资料，或迟到的旧版本盖住新消息。
  const request = ++readingRequest;
  const current = () => request === readingRequest;
  const targets = hit.targets || [];
  CSS.highlights?.delete('search-match');
  if (hit.type === 'friend') {
    fullProfile(hit.id, {top:0, domains:[], introOpen:targets.some(t => t.field === 'profile')});
    locateSearchTargets(targets, t => t.field === 'profile' ? $('friend-introduction') : pane.querySelector('.friend-name h3'));
    return;
  }
  if (hit.type === 'chat') {
    return openRoom(hit.room || hit.id, {closeDetails:true, current});
  }
  if (hit.version) {
    // 搜索的版本和阅读器的聊天范围必须一致。同一聊天中打开作品时保留聊天滚动位置。
    if (selected !== hit.room || roomData?.conversation.id !== hit.room) await openRoom(hit.room, {current});
    if (!current() || selected !== hit.room || roomData?.conversation.id !== hit.room) return;
    return openArtifact(hit.id, hit.version, trigger, {searchTargets:targets});
  }
  const node = await openRoom(hit.room, {around:hit.id, current});
  if (!node) return;
  if (targets.length) locateMessageMatch(node, hit, targets);
  if (!targets.length || !CSS.highlights) {
    node.classList.add('highlight');
    setTimeout(() => node.classList.remove('highlight'), 1800);
  }
}
