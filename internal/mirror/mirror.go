package mirror

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"proxylight/internal/observability"
	"sync"
	"sync/atomic"
	"time"
)

type Task struct {
	Request  *http.Request
	Deadline time.Time
	Release  func()
}
type Pool struct {
	q         chan Task
	used      atomic.Int64
	budget    int64
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	mu        sync.RWMutex
	closed    bool
	m         *observability.Metrics
	transport *http.Transport
}

func New(workers, capacity int, budget int64, m *observability.Metrics) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.MaxConnsPerHost = workers
	t.MaxIdleConnsPerHost = workers
	t.ResponseHeaderTimeout = time.Second
	t.TLSHandshakeTimeout = time.Second
	t.ForceAttemptHTTP2 = true
	p := &Pool{q: make(chan Task, capacity), budget: budget, ctx: ctx, cancel: cancel, m: m, transport: t}
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go p.worker()
	}
	return p
}
func (p *Pool) Event(event, reason string) { p.m.Mirror.WithLabelValues(event, reason).Inc() }
func (p *Pool) Reserve(n int64) (func(), bool) {
	for {
		old := p.used.Load()
		if n > p.budget-old {
			return nil, false
		}
		if p.used.CompareAndSwap(old, old+n) {
			p.m.Buffer.Add(float64(n))
			var once sync.Once
			return func() { once.Do(func() { p.used.Add(-n); p.m.Buffer.Sub(float64(n)) }) }, true
		}
	}
}
func (p *Pool) Enqueue(t Task) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		p.Event("dropped", "shutdown")
		t.Release()
		return
	}
	p.m.Queue.Inc()
	select {
	case p.q <- t:
		p.Event("enqueued", "")
	default:
		p.m.Queue.Dec()
		p.Event("dropped", "queue_full")
		t.Release()
	}
}
func (p *Pool) worker() {
	defer p.wg.Done()
	client := &http.Client{Transport: p.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for t := range p.q {
		p.m.Queue.Dec()
		func() {
			defer t.Release()
			if p.ctx.Err() != nil {
				p.Event("dropped", "shutdown")
				return
			}
			if time.Now().After(t.Deadline) {
				p.Event("dropped", "expired")
				return
			}
			ctx, cancel := context.WithDeadline(p.ctx, t.Deadline)
			defer cancel()
			start := time.Now()
			defer func() { p.m.MirrorDuration.Observe(time.Since(start).Seconds()) }()
			r := t.Request.WithContext(ctx)
			if r.Body != nil {
				r.Body = &countBody{ReadCloser: r.Body, m: p.m}
			}
			resp, e := client.Do(r)
			if e != nil {
				reason := "transport"
				if ctx.Err() != nil {
					reason = "timeout"
				}
				p.Event("error", reason)
				return
			}
			_, e = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			reason := "success"
			if resp.StatusCode >= 400 {
				reason = "http_error"
			}
			if e != nil {
				reason = "body_error"
			}
			p.Event("completed", reason)
		}()
	}
}

type countBody struct {
	io.ReadCloser
	m *observability.Metrics
}

func (b *countBody) Read(v []byte) (int, error) {
	n, e := b.ReadCloser.Read(v)
	b.m.Bytes.Add(float64(n))
	return n, e
}
func (p *Pool) Close(ctx context.Context) {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.q)
	}
	p.mu.Unlock()
	done := make(chan struct{})
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		p.cancel()
		<-done
	}
	p.cancel()
	p.transport.CloseIdleConnections()
}

// Capture owns the buffer until EOF transfers ownership to a queued task.
type Capture struct {
	closeOnce sync.Once
	closeErr  error
	source    io.ReadCloser
	mu        sync.Mutex
	data      []byte
	max       int64
	expected  int64
	received  int64
	done      bool
	release   func()
	complete  func([]byte)
	drop      func(string)
}

func NewCapture(src io.ReadCloser, max, expected int64, release func(), complete func([]byte), drop func(string)) *Capture {
	capacity := max
	if expected >= 0 && expected < capacity {
		capacity = expected
	}
	return &Capture{source: src, max: max, expected: expected, data: make([]byte, 0, int(capacity)), release: release, complete: complete, drop: drop}
}
func (c *Capture) Read(v []byte) (int, error) {
	n, e := c.source.Read(v)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done {
		return n, e
	}
	c.received += int64(n)
	if c.received > c.max {
		c.abandon("body_too_large")
		return n, e
	}
	c.data = append(c.data, v[:n]...)
	if e == io.EOF || (e == nil && c.expected >= 0 && c.received == c.expected) {
		if c.expected >= 0 && c.received != c.expected {
			c.abandon("incomplete_body")
		} else {
			c.done = true
			c.complete(c.data)
			c.data = nil
		}
	} else if e != nil {
		c.abandon("incomplete_body")
	}
	return n, e
}
func (c *Capture) abandon(reason string) {
	if c.done {
		return
	}
	c.done = true
	c.data = nil
	c.release()
	c.drop(reason)
}
func (c *Capture) Close() error {
	c.closeOnce.Do(func() { c.closeErr = c.source.Close() })
	c.mu.Lock()
	c.abandon("incomplete_body")
	c.mu.Unlock()
	return c.closeErr
}
func Body(b []byte) io.ReadCloser { return io.NopCloser(bytes.NewReader(b)) }
