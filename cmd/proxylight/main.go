package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"proxylight/internal/app"
	"proxylight/internal/config"
	kube "proxylight/internal/controller/kubernetes"
	"proxylight/internal/router"
	"syscall"
	"time"
)

func main() {
	if e := run(); e != nil {
		slog.Error("application stopped", "error", e)
		os.Exit(1)
	}
}
func run() error {
	path := flag.String("config", "configs/minimal.yaml", "configuration file")
	check := flag.Bool("check-config", false, "validate configuration and exit")
	source := flag.String("source", "file", "file or kubernetes")
	class := flag.String("ingress-class", "proxylight", "IngressClass name")
	api := flag.String("kube-api", "", "Kubernetes HTTPS API URL (default in-cluster)")
	token := flag.String("kube-token-file", "", "service account token file")
	ca := flag.String("kube-ca-file", "", "API CA bundle")
	kubeTLS := flag.Bool("kube-tls", false, "serve TLS using Ingress Secrets")
	flag.Parse()
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if *source != "file" && *source != "kubernetes" {
		return fmt.Errorf("source must be file or kubernetes")
	}
	bootstrap, e := config.Load(*path)
	if e != nil {
		return e
	}
	if *source == "kubernetes" && (len(bootstrap.Routes) > 0 || len(bootstrap.Upstreams) > 0 || bootstrap.Server.CertFile != "") {
		return fmt.Errorf("Kubernetes bootstrap must not contain routes, upstreams or file certificates")
	}
	if *kubeTLS && *source != "kubernetes" {
		return fmt.Errorf("kube-tls requires Kubernetes source")
	}
	if *check {
		c, e := config.Load(*path)
		if e != nil {
			return e
		}
		_, e = router.New(c.Routes)
		if e == nil {
			fmt.Println("configuration valid")
		}
		return e
	}
	a, e := app.New(*path)
	if e != nil {
		return e
	}
	defer a.Close(context.Background())
	c := a.Config()
	server := &http.Server{Addr: c.Server.Listen, Handler: a, ReadHeaderTimeout: time.Duration(c.Server.ReadHeaderTimeout), IdleTimeout: time.Duration(c.Server.IdleTimeout), MaxHeaderBytes: c.Server.MaxHeaderBytes}
	admin := &http.Server{Addr: c.Admin.Listen, Handler: a.Admin(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *source == "kubernetes" {
		client, err := kube.NewClient(*api, *token, *ca)
		if err != nil {
			return err
		}
		a.UseExternal()
		controller := kube.New(client, c, *class, a.Apply, a.Metrics.Registry)
		go controller.Run(ctx)
	} else {
		go a.Watch(ctx)
	}
	if *kubeTLS {
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.GetCertificate}
	}
	errs := make(chan error, 2)
	go func() { errs <- admin.ListenAndServe() }()
	go func() {
		slog.Info("listening", "address", server.Addr)
		if c.Server.CertFile != "" || *kubeTLS {
			errs <- server.ListenAndServeTLS(c.Server.CertFile, c.Server.KeyFile)
		} else {
			errs <- server.ListenAndServe()
		}
	}()
	select {
	case <-ctx.Done():
	case e = <-errs:
		stop()
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		server.Close()
	}
	a.Close(shutdown)
	admin.Shutdown(shutdown)
	if e == http.ErrServerClosed {
		return nil
	}
	return e
}
