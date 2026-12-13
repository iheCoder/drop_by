window.addEventListener('DOMContentLoaded', async () => {
  const originalFetch = window.fetch;
  let error = '';
  try {
    const check = (ok, message) => { if (!ok) throw new Error(message); };
    async function waitFor(test, message) {
      const start = performance.now();
      while (!test()) {
        check(performance.now() - start < 5000, message);
        await new Promise(requestAnimationFrame);
      }
    }
    await waitFor(() => roomData, '未载入聊天');
    const find = selector => $('capability-page').querySelector(selector);
    const tab = key => find('nav [data-tab=' + key + ']').click();
    const card = () => find('[aria-label="查看演示文稿详情"]').closest('article');
    const action = () => card().querySelector('.tile-actions').textContent.trim();
    const detail = () => card().querySelector('h3 button').click();
    const dialog = () => find('dialog');
    const close = () => find('[data-do=exit]').click();

    // 故意延迟安装记录。技能目录可以先读，发现页和打开的详情都不能提前提供安装操作。
    let releaseLog, releaseTools, failLog = false, failSkills = false;
    const logGate = new Promise(resolve => { releaseLog = resolve; });
    const toolGate = new Promise(resolve => { releaseTools = resolve; });
    const tools = [];
    window.fetch = async (path, options) => {
      if (path === '/api/installations') {
        await logGate;
        if (failLog) return Response.json({error:'读取记录失败'}, {status:503});
      }
      if (path === '/api/capabilities?kind=skill' && failSkills) {
        return Response.json({error:'读取技能失败'}, {status:503});
      }
      if (path === '/api/capabilities' || path.startsWith('/api/capabilities?conversation_id=')) {
        tools.push(path);
        // 即使先前的请求在切换后才返回，旧工具和错误信息也不能进入新页面。
        if (tools.length === 1) {
          await toolGate;
          return Response.json({error:'过期的工具错误'}, {status:503});
        }
      }
      return originalFetch(path, options);
    };
    openCapabilities();
    check(!tools.length, '打开技能页请求了完整工具目录');
    await waitFor(() => find('nav small').textContent === '1', '技能数量被安装记录阻塞');
    check(!find('select,[data-do=how],[data-do=back],[data-sort]'), '目录仍有冗余操作');
    detail();
    check(!card().querySelector('[data-do=install]') && !find('dialog [data-do=install]') && !dialog().textContent.includes('未安装'), '读取期间误报未安装');
    releaseLog();
    await waitFor(() => action() === '已停用' && find('dialog [data-do=toggle]'), '已打开的详情没有同步为停用');
    find('dialog [data-do=toggle]').click();
    await waitFor(() => !dialog().open && action() === '已安装', '启用后未刷新');
    tab('history');
    check(find('.record') && !tools.length, '技能操作或查看历史连接了 MCP');

    // 工具响应挂起时可以直接返回技能页。再次进入工具时只查全局目录。
    tab('tools');
    check(tools.length === 1, '没有按需读取工具');
    tab('installed');
    check(find('[role=switch]')?.getAttribute('aria-checked') === 'true', '慢工具阻塞了已安装页');
    releaseTools();
    await new Promise(requestAnimationFrame);
    check(!find('[data-issues]').textContent && find('[role=switch]'), '离开工具页后旧请求改写了技能目录');
    tab('tools');
    await waitFor(() => find('.tile'), '工具没有加载');
    check(!find('[data-scope]') && tools.length === 2 && tools.every(url => url === '/api/capabilities'), '工具页带入了当前聊天');
    const tile = find('.tile');
    check(tile.querySelectorAll('button').length === 1, '工具卡片重复提供详情入口');
    tile.click();
    check(dialog().open && find('dialog code') && find('dialog details p')?.textContent, '工具详情缺少原始说明');
    find('dialog [data-do=dismiss]').click();
    await waitFor(() => !dialog().open, '工具详情无法关闭');

    // 切换来源不丢草稿。拦截真实表单发出的请求，避免写入其他安装记录。
    tab('installed');
    find('[data-do=import]').click();
    const form = find('#skill-import'), requests = [];
    const fetchPages = window.fetch;
    window.fetch = async (path, options) => {
      if (options?.method !== 'POST') return fetchPages(path, options);
      if (path.endsWith('?preview=1')) return fetchPages(path, options);
      if (options.body instanceof FormData) {
        requests.push([path, [...options.body.keys()].map(decodeURIComponent)]);
      } else requests.push([path, JSON.parse(options.body)]);
      return Response.json({error:'模拟导入失败'}, {status:400});
    };
    // 用浏览器的 FileList 模拟选择器，真实请求服务端解析 YAML，确认前不安装。
    const selection = new DataTransfer();
    const entry = new File(['---\nname: notes\ndescription: 读书笔记\n---\n正文'], 'SKILL.md');
    Object.defineProperty(entry, 'webkitRelativePath', {value:'读书笔记/SKILL.md'});
    selection.items.add(entry);
    form.elements.folder.files = selection.files;
    form.elements.folder.dispatchEvent(new Event('change'));
    await waitFor(() => find('[data-summary]').textContent.includes('notes'), '没有显示技能预览');
    check(!requests.length && !form.querySelector('[name=local]'), '预览时安装或仍然要求填写路径');
    find('[data-source=github]').click();
    form.elements.repo.value = 'org/repo';
    form.elements.path.value = 'skills/slides';
    form.elements.ref.value = 'v2';
    find('[data-source=local]').click();
    form.requestSubmit();
    await waitFor(() => !form.inert, '本机导入失败后无法重试');
    find('[data-source=github]').click();
    form.requestSubmit();
    await waitFor(() => !form.inert, '仓库导入失败后无法重试');
    check(JSON.stringify(requests) === JSON.stringify([
      ['/api/skills/upload', ['读书笔记/SKILL.md']],
      ['/api/install', {source:'github',id:'org/repo',path:'skills/slides',ref:'v2'}]
    ]), '导入来源切换后参数串用或丢失');
    window.fetch = fetchPages;
    find('dialog [data-do=dismiss]').click();
    await waitFor(() => !dialog().open, '导入弹窗没有关闭');

    // 模拟分批返回的浏览器目录。入口在第二批，直接拖到已安装页也应打开同一份预览。
    const batches = [[{fullPath:'/notes/参考.txt', file:done => done(new File(['摘要'],'参考.txt'))}],
      [{fullPath:'/notes/SKILL.md', file:done => done(entry)}], []];
    const dir = {isDirectory:true, createReader:() => ({readEntries:done => done(batches.shift())})};
    const transfer = {types:['Files'], items:[{kind:'file', webkitGetAsEntry:()=>dir}]};
    function drag(type) {
      const event = new Event(type, {bubbles:true,cancelable:true});
      Object.defineProperty(event, 'dataTransfer', {value:transfer});
      find('.scroller').dispatchEvent(event);
      return event.defaultPrevented;
    }
    check(drag('dragover'), '已安装页没有接管文件拖放');
    await waitFor(() => getComputedStyle(find('.folder-overlay')).opacity === '1', '整页没有显示接收区域');
    check(drag('drop'), '拖入会触发浏览器打开文件');
    await waitFor(() => find('[data-summary]')?.textContent.includes('2 个文件'), '未读取第二批文件');
    check(!batches.length && !find('.folder-pick:not([hidden])'), '目录未读完或没有切换至预览');
    dialog().close();
    tab('discover');
    check(!drag('dragover'), '发现页不应抢占拖放');
    close();

    // 安装记录不可用不意味着没有安装。重试完成后，详情和列表应同时恢复真实状态。
    failLog = true;
    openCapabilities();
    await waitFor(() => action() === '状态未知', '读取失败后误报未安装');
    detail();
    check(!find('dialog [data-do=install]') && dialog().textContent.includes('状态未知'), '详情未体现读取失败');
    failLog = false;
    find('dialog [data-do=refresh]').click();
    await waitFor(() => action() === '已安装' && find('dialog [data-do=toggle]'), '重试未恢复已安装状态');
    check(find('[aria-label="安装PDF 工具箱"]'), '确认未安装的技能没有安装入口');
    dialog().close();
    close();

    // 反过来，目录出错也不能把 0 个技能当成事实，已读到的历史仍然可以查看。
    failSkills = true;
    openCapabilities();
    await waitFor(() => action() === '状态未知', '技能目录失败后误报未安装');
    check(find('nav small').textContent !== '0', '读取失败被显示为空目录');
    tab('history');
    check(find('.record')?.textContent.includes('pptx'), '读取技能出错遮蔽了安装记录');
    check(tools.length === 2, '重新读取技能时连接了 MCP');
  } catch (e) {
    error = e.stack || String(e);
  }
  await originalFetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
