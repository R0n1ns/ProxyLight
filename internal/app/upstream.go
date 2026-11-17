package app

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/url"
	"proxylight/internal/config"
	"sync"
	"sync/atomic"
	"time"
)

type endpoint struct {
	url       *url.URL
	healthy   atomic.Bool
	failures  int
	successes int
}
type upstream struct {
	endpoints []*endpoint
	next      atomic.Uint64
	transport *http.Transport
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	fallback  string
}

func newUpstream(c config.Upstream) *upstream {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.MaxConnsPerHost = 128
	t.MaxIdleConnsPerHost = 32
	t.MaxIdleConns = 256
	t.ResponseHeaderTimeout = time.Duration(c.Timeout)
	t.ForceAttemptHTTP2 = true
	u := &upstream{transport: t, fallback: c.Fallback}
	for _, s := range c.Endpoints {
		v, _ := url.Parse(s)
		e := &endpoint{url: v}
		e.healthy.Store(true)
		u.endpoints = append(u.endpoints, e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	u.cancel = cancel
	if c.HealthPath != "" {
		u.wg.Add(1)
		go func() {
			defer u.wg.Done()
			ticker := time.NewTicker(2*time.Second + time.Duration(rand.IntN(400))*time.Millisecond)
			defer ticker.Stop()
			client := http.Client{Transport: t, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					for _, e := range u.endpoints {
						target := *e.url
						target.Path = c.HealthPath
						r, _ := http.NewRequestWithContext(ctx, "GET", target.String(), nil)
						resp, err := client.Do(r)
						ok := err == nil && resp.StatusCode < 400
						if resp != nil {
							resp.Body.Close()
						}
						if ok {
							e.failures = 0
							e.successes++
							if e.successes >= 2 {
								e.healthy.Store(true)
							}
						} else {
							e.successes = 0
							e.failures++
							if e.failures >= 2 {
								e.healthy.Store(false)
							}
						}
					}
				}
			}
		}()
	}
	return u
}
func (u *upstream) pick() *url.URL {
	n := len(u.endpoints)
	start := int(u.next.Add(1) - 1)
	for i := 0; i < n; i++ {
		e := u.endpoints[(start+i)%n]
		if e.healthy.Load() {
			return e.url
		}
	}
	return nil
}
func (u *upstream) close() { u.cancel(); u.wg.Wait(); u.transport.CloseIdleConnections() }
