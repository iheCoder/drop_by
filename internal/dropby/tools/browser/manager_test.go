package browser

import "testing"

func TestFinishWork(t *testing.T) {
	// 一项工作可能由多位成员处理。工作重新排队时保留，真正结束时一起释放，且保留另一项工作。
	b := &Manager{}
	for _, id := range []string{"a", "b"} {
		w := &Worker{}
		w.current.Store("work", "original")
		w.current.Store("other", "second")
		b.workers.Store(id, w)
	}
	for _, finished := range []bool{false, true} {
		checks := 0
		b.Finish("work", func() bool { checks++; return finished })
		if checks != 1 {
			t.Fatal("工作终态查询次数", checks)
		}
		for _, id := range []string{"a", "b"} {
			w := b.Worker(id)
			if _, ok := w.current.Load("work"); ok == finished {
				t.Fatal(id, finished)
			}
			if page, _ := w.current.Load("other"); page != "second" {
				t.Fatal("误清另一项工作")
			}
		}
	}
}
