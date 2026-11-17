package app

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"golang.org/x/time/rate"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httputil"
	"net/http/pprof"
	"net/url"
	"os"
	"proxylight/internal/config"
	"proxylight/internal/mirror"
	"proxylight/internal/observability"
	"proxylight/internal/router"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"
)

type snapshot struct {
	c         *config.Config
	router    *router.Router
	upstreams map[string]*upstream
	limits    map[string]*rate.Limiter
	mu        sync.Mutex
	users     int
	retired   bool
	certs     map[string]*tls.Certificate
}

// ReverseProxy otherwise allocates a 32 KiB response buffer for every request.
// Inflight admission bounds simultaneous buffers; sync.Pool permits GC reclamation.
type responseBufferPool struct{ pool sync.Pool }

func (p *responseBufferPool) Get() []byte {
	if b := p.pool.Get(); b != nil {
		return b.([]byte)
	}
	return make([]byte, 32<<10)
}
func (p *responseBufferPool) Put(b []byte) {
	if cap(b) >= 32<<10 {
		p.pool.Put(b[:32<<10])
	}
}

var responseBuffers responseBufferPool

func (s *snapshot) release() {
	s.mu.Lock()
	s.users--
	closeNow := s.retired && s.users == 0
	s.mu.Unlock()
	if closeNow {
		s.close()
	}
}
func (s *snapshot) close() {
	for _, u := range s.upstreams {
		u.close()
	}
}
func compile(c *config.Config) (*snapshot, error) {
	r, e := router.New(c.Routes)
	if e != nil {
		return nil, e
	}
	s := &snapshot{c: c, router: r, upstreams: map[string]*upstream{}, limits: map[string]*rate.Limiter{}}
	for n, u := range c.Upstreams {
		s.upstreams[n] = newUpstream(u)
	}
	for _, r := range c.Routes {
		if r.Limit.RPS > 0 {
			s.limits[r.ID] = rate.NewLimiter(rate.Limit(r.Limit.RPS), r.Limit.Burst)
		}
	}
	return s, nil
}

type App struct {
	mu       sync.RWMutex
	reload   sync.Mutex
	current  *snapshot
	retired  []*snapshot
	path     string
	pool     *mirror.Pool
	Metrics  *observability.Metrics
	slots    chan struct{}
	closed   bool
	token    string
	external bool
	ready    bool
}

func New(path string) (*App, error) {
	c, e := config.Load(path)
	if e != nil {
		return nil, e
	}
	if c.Admin.Pprof && os.Getenv(c.Admin.TokenEnv) == "" {
		return nil, fmt.Errorf("pprof requires a nonempty admin token")
	}
	s, e := compile(c)
	if e != nil {
		return nil, e
	}
	m := observability.New()
	a := &App{path: path, current: s, Metrics: m, slots: make(chan struct{}, c.Server.MaxInflight), token: os.Getenv(c.Admin.TokenEnv)}
	a.pool = mirror.New(c.Runtime.Workers, c.Runtime.Queue, c.Runtime.Budget, m)
	a.ready = true
	m.Last.SetToCurrentTime()
	if c.Admin.Pprof {
		runtime.SetBlockProfileRate(c.Admin.BlockProfileRate)
		runtime.SetMutexProfileFraction(c.Admin.MutexProfileFraction)
	}
	return a, nil
}
func (a *App) Config() config.Config { a.mu.RLock(); defer a.mu.RUnlock(); return *a.current.c }
func (a *App) Reload() error {
	a.reload.Lock()
	defer a.reload.Unlock()
	e := a.doReload()
	outcome := "success"
	if e != nil {
		outcome = "error"
	}
	a.Metrics.Reload.WithLabelValues(outcome).Inc()
	return e
}
func (a *App) doReload() error {
	if a.external {
		return fmt.Errorf("file reload disabled for external source")
	}
	c, e := config.Load(a.path)
	if e != nil {
		return e
	}
	return a.publish(c, nil)
}

func (a *App) UseExternal() {
	a.reload.Lock()
	defer a.reload.Unlock()
	a.mu.Lock()
	a.external = true
	a.ready = false
	a.mu.Unlock()
}
func (a *App) Apply(c *config.Config, certs map[string]*tls.Certificate) error {
	a.reload.Lock()
	defer a.reload.Unlock()
	b, e := json.Marshal(c)
	if e != nil {
		return e
	}
	validated, e := config.Parse(b)
	if e != nil {
		return e
	}
	return a.publish(validated, certs)
}
func (a *App) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	name := strings.ToLower(hello.ServerName)
	if c := a.current.certs[name]; c != nil {
		return c, nil
	}
	if dot := strings.IndexByte(name, '.'); dot > 0 {
		if c := a.current.certs["*"+name[dot:]]; c != nil {
			return c, nil
		}
	}
	return nil, fmt.Errorf("no certificate for requested SNI")
}
func (a *App) publish(c *config.Config, certs map[string]*tls.Certificate) error {
	a.mu.RLock()
	old := a.current
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		return fmt.Errorf("shutting down")
	}
	active := a.retired[:0]
	for _, previous := range a.retired {
		previous.mu.Lock()
		busy := previous.users > 0
		previous.mu.Unlock()
		if busy {
			active = append(active, previous)
		}
	}
	a.retired = active
	if len(active) >= 8 {
		return fmt.Errorf("too many active configuration generations; retry after requests complete")
	}
	if !reflect.DeepEqual(c.Server, old.c.Server) || !reflect.DeepEqual(c.Admin, old.c.Admin) || c.Runtime != old.c.Runtime {
		return fmt.Errorf("static settings changed: restart required")
	}
	s, e := compile(c)
	if e != nil {
		return e
	}
	a.mu.Lock()
	a.current = s
	s.certs = certs
	a.ready = true
	old.mu.Lock()
	old.retired = true
	done := old.users == 0
	old.mu.Unlock()
	a.mu.Unlock()
	if done {
		old.close()
	} else {
		a.retired = append(a.retired, old)
	}
	a.Metrics.Last.SetToCurrentTime()
	return nil
}
func (a *App) Watch(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	last, _ := os.ReadFile(a.path)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b, e := os.ReadFile(a.path)
			if e != nil || string(b) == string(last) {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
			stable, err := os.ReadFile(a.path)
			if err != nil || string(stable) != string(b) {
				continue
			}
			last = b
			if e = a.Reload(); e != nil {
				slog.Warn("reload rejected", "error", e)
			} else {
				slog.Info("configuration reloaded")
			}
		}
	}
}
func (a *App) Admin() http.Handler {
	mux := http.NewServeMux()
	if a.Config().Admin.Pprof {
		secure := func(handler http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					w.WriteHeader(405)
					return
				}
				if a.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+a.token)) != 1 {
					w.WriteHeader(403)
					return
				}
				handler(w, r)
			}
		}
		mux.HandleFunc("/debug/pprof/", secure(pprof.Index))
		mux.HandleFunc("/debug/pprof/profile", secure(pprof.Profile))
		mux.HandleFunc("/debug/pprof/symbol", secure(pprof.Symbol))
		mux.HandleFunc("/debug/pprof/trace", secure(pprof.Trace))
	}
	mux.Handle("/metrics", a.Metrics.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		defer a.mu.RUnlock()
		if a.closed || !a.ready {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	})
	mux.HandleFunc("/reload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		if a.token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+a.token)) != 1 {
			w.WriteHeader(403)
			return
		}
		if e := a.Reload(); e != nil {
			http.Error(w, "configuration rejected; see logs", 400)
			slog.Warn("reload rejected", "error", e)
			return
		}
		w.WriteHeader(204)
	})
	return mux
}

type response struct {
	http.ResponseWriter
	status int
}

func (w *response) WriteHeader(s int) {
	if s >= 200 && w.status == 0 {
		w.status = s
	}
	w.ResponseWriter.WriteHeader(s)
}
func (w *response) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(b)
}
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *response) Flush() {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}
func (a *App) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	start := time.Now()
	w := &response{ResponseWriter: out}
	routeID := "unmatched"
	a.Metrics.Inflight.Inc()
	defer func() {
		a.Metrics.Inflight.Dec()
		status := w.status
		if status == 0 {
			status = 200
		}
		a.Metrics.Requests.WithLabelValues(routeID, fmt.Sprintf("%dxx", status/100)).Inc()
		a.Metrics.Duration.WithLabelValues(routeID).Observe(time.Since(start).Seconds())
		if status >= 500 || rand.IntN(100) == 0 {
			slog.Info("routing decision", "route_id", routeID, "status", status, "duration_ms", time.Since(start).Milliseconds())
		}
	}()
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	default:
		http.Error(w, "overloaded", 503)
		return
	}
	a.mu.RLock()
	if a.closed {
		a.mu.RUnlock()
		http.Error(w, "shutting down", 503)
		return
	}
	s := a.current
	s.mu.Lock()
	s.users++
	s.mu.Unlock()
	a.mu.RUnlock()
	defer s.release()
	var rule *router.Rule
	if s.c.Server.RouterMode == "linear" {
		rule = s.router.Linear(r)
	} else {
		rule = s.router.Match(r)
	}
	if rule == nil {
		http.Error(w, http.StatusText(s.c.Fallback.Status), s.c.Fallback.Status)
		return
	}
	routeID = rule.Config.ID
	if l := s.limits[routeID]; l != nil && !l.Allow() {
		http.Error(w, "rate limit", 429)
		return
	}
	u := s.upstreams[rule.Config.Upstream]
	var target *url.URL
	for u != nil {
		target = u.pick()
		if target != nil {
			break
		}
		u = s.upstreams[u.fallback]
	}
	if target == nil {
		http.Error(w, "no healthy endpoint", 503)
		return
	}
	a.prepareMirror(s, rule.Config, r)
	// ReverseProxy may omit a zero-length body or stop before EOF after an
	// early upstream response. Explicitly retire our wrapper in either case.
	if capture, ok := r.Body.(*mirror.Capture); ok {
		defer capture.Close()
	}
	proxy := httputil.ReverseProxy{BufferPool: &responseBuffers, Transport: u.transport, Rewrite: func(p *httputil.ProxyRequest) { p.SetURL(target); p.Out.Host = target.Host; p.SetXForwarded() }, ErrorHandler: func(w http.ResponseWriter, r *http.Request, e error) {
		status := 502
		if v, ok := e.(interface{ Timeout() bool }); ok && v.Timeout() {
			status = 504
		}
		reason := "transport"
		if status == 504 {
			reason = "timeout"
		}
		a.Metrics.UpstreamErrors.WithLabelValues(reason).Inc()
		http.Error(w, http.StatusText(status), status)
	}}
	proxy.ServeHTTP(w, r)
}
func (a *App) prepareMirror(s *snapshot, c config.Route, r *http.Request) {
	m := c.Mirror
	if !m.Enabled || m.Ratio == 0 {
		return
	}
	allowed := m.Methods
	if len(allowed) == 0 {
		allowed = []string{"GET", "HEAD"}
	}
	ok := false
	for _, v := range allowed {
		ok = ok || v == r.Method
	}
	if !ok || r.Header.Get("Upgrade") != "" || len(r.Trailer) > 0 || r.ContentLength > m.MaxBody {
		a.pool.Event("skipped", "ineligible")
		return
	}
	if rand.Float64() >= m.Ratio {
		return
	}
	a.pool.Event("selected", "")
	deadline := time.Now().Add(time.Duration(m.Timeout))
	reserve := m.MaxBody
	if r.ContentLength == 0 || r.Body == nil || r.Body == http.NoBody {
		reserve = 0
	}
	release, ok := a.pool.Reserve(reserve)
	if !ok {
		a.pool.Event("dropped", "memory_budget")
		return
	}
	u := s.upstreams[m.Upstream]
	target := u.pick()
	if target == nil {
		release()
		a.pool.Event("dropped", "unhealthy")
		return
	}
	req := r.Clone(context.Background())
	req.RequestURI = ""
	req.Header = make(http.Header)
	for _, h := range m.Headers {
		if forbiddenShadowHeader(h, r.Header) {
			continue
		}
		for _, v := range r.Header.Values(h) {
			req.Header.Add(h, v)
		}
	}
	pr := httputil.ProxyRequest{In: r, Out: req}
	pr.SetURL(target)
	req.Host = target.Host
	req.TransferEncoding = nil
	req.Trailer = nil
	req.GetBody = nil
	s.mu.Lock()
	s.users++
	s.mu.Unlock()
	var once sync.Once
	free := func() { once.Do(func() { release(); s.release() }) }
	complete := func(b []byte) {
		req.Body = mirror.Body(b)
		req.ContentLength = int64(len(b))
		a.pool.Enqueue(mirror.Task{Request: req, Deadline: deadline, Release: free})
	}
	if reserve == 0 {
		complete(nil)
		return
	}
	r.Body = mirror.NewCapture(r.Body, m.MaxBody, r.ContentLength, free, complete, func(reason string) { a.pool.Event("dropped", reason) })
}

func forbiddenShadowHeader(name string, headers http.Header) bool {
	switch strings.ToLower(name) {
	case "authorization", "cookie", "proxy-authorization", "connection", "keep-alive", "proxy-connection", "te", "trailer", "transfer-encoding", "upgrade", "host", "content-length", "forwarded", "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto":
		return true
	}
	for _, line := range headers.Values("Connection") {
		for _, token := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(token), name) {
				return true
			}
		}
	}
	return false
}
func (a *App) Close(ctx context.Context) {
	a.reload.Lock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		a.reload.Unlock()
		return
	}
	a.closed = true
	s := a.current
	s.mu.Lock()
	s.retired = true
	done := s.users == 0
	s.mu.Unlock()
	a.mu.Unlock()
	a.reload.Unlock()
	a.pool.Close(ctx)
	if done {
		s.close()
	}
}
