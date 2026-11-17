package kubernetes

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"github.com/prometheus/client_golang/prometheus"
	"log/slog"
	"math/rand/v2"
	"proxylight/internal/config"
	"sync"
	"time"
)

var resources = map[string]string{"ingressclasses": "/apis/networking.k8s.io/v1/ingressclasses", "ingresses": "/apis/networking.k8s.io/v1/ingresses", "services": "/api/v1/services", "endpointslices": "/apis/discovery.k8s.io/v1/endpointslices", "secrets": "/api/v1/secrets", "proxypolicies": "/apis/proxylight.io/v1alpha1/proxypolicies"}

type Controller struct {
	Client  *Client
	Base    config.Config
	Class   string
	Apply   func(*config.Config, map[string]*tls.Certificate) error
	mu      sync.Mutex
	state   State
	synced  map[string]bool
	events  chan struct{}
	errors  *prometheus.CounterVec
	contact *prometheus.GaugeVec
	success prometheus.Gauge
}

func New(client *Client, base config.Config, class string, apply func(*config.Config, map[string]*tls.Certificate) error, registry *prometheus.Registry) *Controller {
	c := &Controller{Client: client, Base: base, Class: class, Apply: apply, state: State{}, synced: map[string]bool{}, events: make(chan struct{}, 1), errors: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "proxylight_kubernetes_errors_total", Help: "Kubernetes source failures"}, []string{"operation", "resource"}), contact: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "proxylight_kubernetes_last_contact_timestamp_seconds", Help: "Last collection contact"}, []string{"resource"}), success: prometheus.NewGauge(prometheus.GaugeOpts{Name: "proxylight_kubernetes_last_sync_timestamp_seconds", Help: "Last successful reconciliation"})}
	registry.MustRegister(c.errors, c.contact, c.success)
	return c
}
func (c *Controller) notify() {
	select {
	case c.events <- struct{}{}:
	default:
	}
}
func (c *Controller) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for name, path := range resources {
		wg.Add(1)
		go func() { defer wg.Done(); c.observe(ctx, name, path) }()
	}
	defer wg.Wait()
	retry := time.NewTicker(5 * time.Second)
	defer retry.Stop()
	var previous [32]byte
	var published [32]byte
	for {
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
		case <-c.events:
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
		c.mu.Lock()
		ready := len(c.synced) == len(resources)
		copyState := State{}
		for name, objects := range c.state {
			copyState[name] = map[string]Object{}
			for k, v := range objects {
				copyState[name][k] = v
			}
		}
		c.mu.Unlock()
		if !ready {
			continue
		}
		b, _ := json.Marshal(copyState)
		digest := sha256.Sum256(b)
		if digest == previous {
			continue
		}
		cfg, certs, e := Translate(c.Base, copyState, c.Class)
		if e == nil {
			certData := map[string][][]byte{}
			for h, cert := range certs {
				certData[h] = cert.Certificate
			}
			data, _ := json.Marshal(struct {
				Config       *config.Config
				Certificates map[string][][]byte
			}{cfg, certData})
			semantic := sha256.Sum256(data)
			if semantic == published {
				previous = digest
				continue
			}
			e = c.Apply(cfg, certs)
			if e == nil {
				published = semantic
			}
		}
		if e != nil {
			c.errors.WithLabelValues("reconcile", "").Inc()
			slog.Warn("Kubernetes reconciliation rejected", "error", e)
			continue
		}
		previous = digest
		c.success.SetToCurrentTime()
	}
}
func (c *Controller) observe(ctx context.Context, name, path string) {
	delay := time.Second
	for ctx.Err() == nil {
		objects, rv, e := c.Client.List(ctx, path)
		if e == nil {
			c.mu.Lock()
			c.state[name] = objects
			c.synced[name] = true
			c.mu.Unlock()
			c.contact.WithLabelValues(name).SetToCurrentTime()
			c.notify()
			delay = time.Second
			e = c.Client.Watch(ctx, path, rv, func(typ string, o Object) error {
				c.mu.Lock()
				if len(c.state[name]) >= 50000 {
					c.mu.Unlock()
					return fmt.Errorf("collection object limit exceeded")
				}
				if typ == "DELETED" {
					delete(c.state[name], key(o.Metadata))
				} else {
					c.state[name][key(o.Metadata)] = o
				}
				c.mu.Unlock()
				c.contact.WithLabelValues(name).SetToCurrentTime()
				c.notify()
				return nil
			})
		}
		if ctx.Err() != nil {
			return
		}
		c.errors.WithLabelValues("list_watch", name).Inc()
		slog.Warn("Kubernetes source reconnecting", "resource", name, "error", e)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay + time.Duration(rand.IntN(500))*time.Millisecond):
		}
		if delay < 30*time.Second {
			delay *= 2
		}
	}
}
