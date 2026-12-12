package web

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestWebCacheConcurrentIsolationAndFailure(t *testing.T) {
	// 缓存层并发合并同请求；不同聊天、不同路径及不同 URL 参数不可共享。
	var cache Cache
	cached := func(ctx context.Context, room, path, url string, fetch func() (map[string]any, error)) (any, error) {
		return cache.Fetch(ctx, room, "https://example.com", "test", Request{Path: path, Body: map[string]any{"url": url}}, fetch)
	}
	var calls atomic.Int32
	fetch := func() (map[string]any, error) { calls.Add(1); return map[string]any{"content": "page"}, nil }
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := cached(context.Background(), "room", "fetch", "https://example.com?a=1", fetch)
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent requests=%d", calls.Load())
	}
	for _, input := range []struct{ room, path, url string }{{"other", "fetch", "https://example.com?a=1"}, {"room", "search", "https://example.com?a=1"}, {"room", "fetch", "https://example.com?a=2"}} {
		if _, err := cached(context.Background(), input.room, input.path, input.url, fetch); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("scope mismatch=%d", calls.Load())
	}
	failed := func() (map[string]any, error) { return nil, errors.New("unavailable") }
	if _, err := cached(context.Background(), "room", "fetch", "fail", failed); err == nil {
		t.Fatal("failure hidden")
	}
	if _, err := cached(context.Background(), "room", "fetch", "fail", fetch); err != nil {
		t.Fatal("failure cached", err)
	}
	// 等待者取消不影响请求发起者，也不会把取消结果留下缓存。
	entered, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		_, err := cached(context.Background(), "room", "fetch", "waiting", func() (map[string]any, error) { close(entered); <-release; return fetch() })
		finished <- err
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cached(ctx, "room", "fetch", "waiting", fetch); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait cancellation: %v", err)
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}
