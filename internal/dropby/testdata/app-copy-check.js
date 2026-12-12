window.addEventListener('DOMContentLoaded', async () => {
  async function wait(test, message) {
    const start = performance.now();
    while (!test()) {
      if (performance.now() - start > 5000) throw Error(message);
      await new Promise(requestAnimationFrame);
    }
  }
  let error = '';
  try {
    await wait(() => roomData?.artifacts.length,'没有加载作品');
    const app = roomData.artifacts[0];
    await openArtifact(app.id, app.version, $('show-artifacts'), {instance:'副本'});
    await wait(() => document.querySelector('#artifact-preview-pane iframe')?.contentWindow.dropby?.instance === '副本','未进入旧格式副本');
    $('version-trigger').click();
    const upgrade = () => document.querySelector('.app-archive .upgrade');
    await wait(() => upgrade()?.hidden === false,'清空后复制的存档缺少迁移入口');
    upgrade().click();
    await wait(() => upgrade().hidden && document.querySelectorAll('.app-log section').length === 5,'升级后没有刷新迁移入口和历史');
  } catch (e) { error = e.stack || String(e); }
  await fetch('/result?error=' + encodeURIComponent(error), {method:'POST'});
});
