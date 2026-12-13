package dropby

import (
	"encoding/json"
	"testing"
)

// 同一份 HTML 先发预览再内嵌。浏览器通过网页自带的测试按钮核对沙箱中的实际点击、
// 临时输入和存档订阅，完整页面、下载和数据库里都不应该出现额外的网页版本。
func TestAppInlineBrowser(t *testing.T) {
	s, c, m := fixture(t)
	e := NewEngine(s, nil, testConfig())
	w := addWork(t, s, c, m, "research")
	run := func(name string, args map[string]any) toolReceipt {
		t.Helper()
		raw, err := e.Tools.Execute(t.Context(), c, m, w, toolCall(name, args))
		var r toolReceipt
		if err != nil || json.Unmarshal([]byte(raw), &r) != nil || r.Status != "succeeded" {
			t.Fatal(raw, err)
		}
		return r
	}
	const page = `<!doctype html><meta name="dropby:summary" content="summary"><script src="/assets/dropby.js"></script>
<style>body{margin:0}main{height:108px}</style>
<main><label><input type="checkbox">整理行李</label><form><input id="draft"><button>添加</button></form></main>
<script>
const check = document.querySelector('input'), draft = document.querySelector('#draft');
const report = () => parent.postMessage({probe:true,draft:draft.value,checked:check.checked,slot:dropby.instance},'*');
dropby.state.subscribe('summary', v => {check.checked = !!v; report()});
check.onchange = () => dropby.state.set('summary',check.checked ? '已整理' : '');
document.querySelector('form').onsubmit = e => {e.preventDefault(); document.querySelector('main').style.height = '208px'};
addEventListener('message', e => {
  if (e.data === 'check') {draft.value = '半句话'; check.click()}
  if (e.data === 'grow') document.querySelector('button').click();
  if (e.data === 'shrink') document.querySelector('main').style.height = '88px';
  if (e.data === 'probe') report();
});
</script>`
	save := run("save_artifact", map[string]any{"format": "html", "title": "打包", "content": page})
	run("send_message", map[string]any{"messages": []string{"先看看"}, "evidence": []string{save.ID}})
	run("send_message", map[string]any{"messages": []string{"这次直接勾"}, "evidence": []string{save.ID}, "inline": true})
	runReaderBrowser(t, e, "testdata/inline-check.js")
	artifacts, err := s.Artifacts(c.ID)
	if err != nil || len(artifacts) != 1 || artifacts[0].Version != 1 || artifacts[0].Content != page {
		t.Fatal(artifacts, err)
	}
	h := NewHandler(e)
	for _, path := range []string{"/preview", "/download"} {
		if got := requestChat(t, h, "GET", "/api/artifacts/"+artifacts[0].ID+path, "", 200); got.Body.String() != page {
			t.Fatal("网页原稿发生变化", path)
		}
	}
}
