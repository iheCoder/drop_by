// 记录当时能观察到的事实。跨页跳转、元素消失或无法读取时，缺失的信息留空，不重做原操作。
function describeTarget(element) {
  if (!element.isConnected) return;
  const doc = element.ownerDocument;
  const control = element.closest('button, a[href], [role="button"], [aria-pressed]') || element;
  const labelled = control.getAttribute('aria-labelledby')?.split(/\s+/)
    .map((id) => doc.getElementById(id)?.textContent).join(' ').trim();
  const name = control.getAttribute('aria-label') || labelled || control.title || control.alt ||
    control.labels?.[0]?.innerText || control.placeholder ||
    (control.matches('button, a, [role="button"], [role="link"]') ? control.innerText : '');

  // 优先用操作所属的帖子或评论标明对象。没有局部标题时，详情仍可回到实际页面。
  const item = control.closest('article, [role="article"], [itemtype*="Comment"], [role="listitem"], li, ytd-comment-view-model, ytd-watch-metadata');
  // 作者应来自操作所在的内容。尤其在视频页，不能把推荐列表的第一位作者当成当前频道。
  const byline = item
    ? item.querySelector('[rel="author"], [itemprop="author"] [itemprop="name"], meta[itemprop="author"], #owner #channel-name a, #author-text')
    : doc.querySelector('head meta[name="author"], head [itemprop="author"] [itemprop="name"]');
  const comment = item?.matches('ytd-comment-view-model, [itemtype*="Comment"]');
  const subject = comment ? '评论' : item?.querySelector('h1,h2,h3,h4,[role="heading"]')?.innerText?.trim();
  return {
    name: name?.trim() || undefined,
    role: control.getAttribute('role') || control.localName,
    href: control.href || undefined,
    linkTarget: control.target || undefined,
    frame: window !== window.top ? doc.URL : undefined,
    subject: subject && subject !== doc.title && !doc.title.startsWith(subject + ' - ') ? subject : undefined,
    author: byline?.content || byline?.innerText?.trim() || undefined,
    pressed: control.getAttribute('aria-pressed') ?? undefined,
  };
}

// 只读当前命中的元素，不为日志额外等待定位。用同一个 DOM 结点取前后状态，
// 避免网页重绘后把相同位置的另一个按钮当成原按钮。
export async function inspectTarget(page, locator, action, activity) {
  const element = locator ? (await locator.elementHandles())[0] :
    action === 'press' ? await page.$(':focus') : undefined;
  if (!element) return;
  activity.target = await element.evaluate(describeTarget).catch(() => undefined);
  return async (completed) => {
    try {
      if (completed && ['click', 'press'].includes(action) && activity.target?.pressed != null && page.url() === activity.url) {
        const after = await element.evaluate(describeTarget);
        if (after && after.frame === activity.target.frame && after.subject === activity.target.subject &&
            after.author === activity.target.author) {
          activity.after = { name: after.name, pressed: after.pressed };
        }
      }
    } finally {
      await element.dispose();
    }
  };
}
