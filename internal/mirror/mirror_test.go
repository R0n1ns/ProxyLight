package mirror

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"proxylight/internal/observability"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCapture(t *testing.T) {
	for _, tc := range []struct {
		name          string
		max, expected int64
		body          string
		complete      bool
	}{{"known", 8, 3, "abc", true}, {"unknown", 8, -1, "abc", true}, {"oversized", 2, -1, "abc", false}, {"incomplete", 8, 4, "abc", false}} {
		t.Run(tc.name, func(t *testing.T) {
			released := 0
			done := false
			c := NewCapture(io.NopCloser(strings.NewReader(tc.body)), tc.max, tc.expected, func() { released++ }, func(b []byte) {
				done = true
				if string(b) != tc.body {
					t.Fatal(string(b))
				}
				released++
			}, func(string) {})
			io.Copy(io.Discard, c)
			c.Close()
			c.Close()
			if done != tc.complete || released != 1 {
				t.Fatalf("done=%v released=%d", done, released)
			}
		})
	}
}
func TestBudgetAndShutdown(t *testing.T) {
	p := New(1, 1, 8, observability.New())
	release, ok := p.Reserve(8)
	if !ok {
		t.Fatal("reserve")
	}
	if _, ok := p.Reserve(1); ok {
		t.Fatal("over budget")
	}
	release()
	release()
	if p.used.Load() != 0 {
		t.Fatal("leaked budget")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	p.Close(ctx)
	var freed atomic.Bool
	p.Enqueue(Task{Release: func() { freed.Store(true) }})
	if !freed.Load() {
		t.Fatal("enqueue after shutdown leaks")
	}
}

func BenchmarkCapture(b *testing.B) {
	for _, size := range []int{1024, 16384, 65536} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			body := bytes.Repeat([]byte("a"), size)
			b.ReportAllocs()
			b.SetBytes(int64(size))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				capture := NewCapture(io.NopCloser(bytes.NewReader(body)), 65536, int64(size), func() {}, func([]byte) {}, func(string) {})
				io.Copy(io.Discard, capture)
				capture.Close()
			}
		})
	}
}

type interruptedBody struct {
	done   chan struct{}
	closes atomic.Int32
}

func (b *interruptedBody) Read([]byte) (int, error) { <-b.done; return 0, io.EOF }
func (b *interruptedBody) Close() error {
	if b.closes.Add(1) == 1 {
		close(b.done)
	}
	return nil
}

func TestCaptureConcurrentCloseAndReadReleasesOnce(t *testing.T) {
	for attempt := 0; attempt < 50; attempt++ {
		source := &interruptedBody{done: make(chan struct{})}
		var released atomic.Int32
		capture := NewCapture(source, 8, -1, func() { released.Add(1) }, func([]byte) { released.Add(1) }, func(string) {})
		var wg sync.WaitGroup
		wg.Add(9)
		go func() { defer wg.Done(); capture.Read(make([]byte, 8)) }()
		for i := 0; i < 8; i++ {
			go func() { defer wg.Done(); capture.Close() }()
		}
		wg.Wait()
		if source.closes.Load() != 1 || released.Load() != 1 {
			t.Fatalf("source closes=%d releases=%d", source.closes.Load(), released.Load())
		}
	}
}

func TestShutdownWithActiveAndFullQueue(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-r.Context().Done() }))
	defer server.Close()
	p := New(1, 1, 16, observability.New())
	enqueue := func() {
		release, ok := p.Reserve(8)
		if !ok {
			t.Fatal("reserve")
		}
		req, _ := http.NewRequest("GET", server.URL, nil)
		p.Enqueue(Task{Request: req, Deadline: time.Now().Add(10 * time.Second), Release: release})
	}
	enqueue()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	enqueue()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { p.Close(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown hung")
	}
	if p.used.Load() != 0 || len(p.q) != 0 {
		t.Fatalf("budget %d queue %d", p.used.Load(), len(p.q))
	}
}
