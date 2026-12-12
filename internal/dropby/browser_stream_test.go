package dropby

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// 两个闸门由测试服务器控制。第二轮开始后停住、替换生成控件、再停住，
// 最后才交付随机尾句或生成失败。无需依赖模型速度或用静默时长猜结束。
func TestBrowserStreamObservation(t *testing.T) {
	cfg, _ := browserHost(t)
	s, c, m := fixture(t)
	cfgEngine := testConfig()
	cfgEngine.Browser = cfg
	e := NewEngine(s, nil, cfgEngine)
	defer e.browsers.close()
	for _, outcome := range []string{"complete", "interrupted"} {
		t.Run(outcome, func(t *testing.T) {
			next, last := make(chan struct{}), make(chan struct{})
			advance, finish := sync.OnceFunc(func() { close(next) }), sync.OnceFunc(func() { close(last) })
			tail := newID("tail")
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/middle":
					select {
					case <-next:
					case <-r.Context().Done():
					}
				case "/end":
					select {
					case <-last:
					case <-r.Context().Done():
						return
					}
					if outcome == "interrupted" {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					fmt.Fprint(w, tail)
				default:
					w.Header().Set("Content-Type", "text/html")
					fmt.Fprint(w, `<section aria-label="first">First answer <button>Copy answer</button></section>
     <section aria-label="second"><p>Opening</p><button>Generating</button></section>
     <script>
     const second=document.querySelectorAll('section')[1], text=second.querySelector('p')
     fetch('/middle').then(()=>{
       const button=second.querySelector('button')
       button.replaceWith(button.cloneNode(true))
       text.textContent+=' middle'
       return fetch('/end')
     }).then(async response=>{
       const button=second.querySelector('button')
       if(!response.ok){button.textContent='Retry';return}
       text.textContent+=' '+await response.text()
       button.textContent='Copy answer'
     })
     </script>`)
				}
			}))
			defer site.Close()
			defer advance()
			defer finish()
			work := addWork(t, s, c, m, "chat")
			run := func(input map[string]string) string {
				t.Helper()
				got, err := e.Tools.Execute(t.Context(), c, m, work, toolCall("browser", input))
				var rec toolReceipt
				var page struct{ Snapshot string }
				if err != nil || json.Unmarshal([]byte(got), &rec) != nil || rec.Status != "succeeded" || json.Unmarshal(rec.Result, &page) != nil {
					t.Fatal(input, got, err)
				}
				return page.Snapshot
			}
			view := run(map[string]string{"action": "goto", "url": site.URL})
			ref := func(label string) string {
				t.Helper()
				match := regexp.MustCompile(label + ` [^\n]*?\[ref=(\w+)\]`).FindStringSubmatch(view)
				if len(match) < 2 {
					t.Fatal("缺少控件", label, view)
				}
				return match[1]
			}
			region, old := ref(`region "second"`), ref(`button "Generating"`)
			// 页面已加载、首段文字已出现、第一轮甚至已有复制按钮。这三种等待
			// 都会成功，但返回的现场仍在生成，不能当成第二轮已完成的证据。
			for _, args := range []map[string]string{
				{"action": "wait", "options": `{"state":"load","timeout":3000}`},
				{"action": "wait", "text": "Opening", "options": `{"timeout":3000}`},
				{"action": "wait", "text": "Copy answer", "options": `{"timeout":3000}`},
			} {
				if current := run(args); !strings.Contains(current, "Generating") || strings.Contains(current, tail) {
					t.Fatal(current)
				}
			}
			advance()
			view = run(map[string]string{"action": "wait", "ref": old, "options": `{"state":"hidden","timeout":3000}`})
			if !strings.Contains(view, "middle") || ref(`button "Generating"`) == old || strings.Contains(view, tail) {
				t.Fatal("替换控件后应仍在生成", view)
			}

			// 等本轮区域内的结果，再回读该区域。即使旧控件已经消失、旧回答中已有
			// 相同文字，也必须能读到真正的末尾，并能分辨生成中断时的不同页面。
			// 服务器仍扣着最后一段。文档中已存在第一轮复制按钮，此时只有
			// 生效的局部作用域才会满足 hidden，退回全页查找会超时。
			run(map[string]string{"action": "wait", "ref": region, "text": "Copy answer", "options": `{"state":"hidden","timeout":1500}`})
			finish()
			signal := "Copy answer"
			if outcome == "interrupted" {
				signal = "Retry"
			}
			run(map[string]string{"action": "wait", "ref": region, "text": signal, "options": `{"timeout":3000}`})
			answer := run(map[string]string{"action": "observe", "ref": region})
			if strings.Contains(answer, "First answer") || !strings.Contains(answer, signal) || strings.Contains(answer, tail) != (outcome == "complete") || strings.Contains(answer, "Generating") {
				t.Fatal(answer)
			}
		})
	}
}
