package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func main() {
	bench := os.Getenv("FIXTURE_BENCH") == "1"
	benchDelay, err := time.ParseDuration(os.Getenv("FIXTURE_DELAY"))
	if bench && (err != nil || benchDelay < 0 || benchDelay > 10*time.Second) {
		log.Fatal("FIXTURE_DELAY must be between 0s and 10s")
	}
	benchStatus, _ := strconv.Atoi(os.Getenv("FIXTURE_STATUS"))
	if benchStatus == 0 {
		benchStatus = 200
	}
	if benchStatus < 200 || benchStatus > 599 {
		log.Fatal("invalid FIXTURE_STATUS")
	}
	http.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		delay, _ := time.ParseDuration(r.URL.Query().Get("delay"))
		if bench {
			delay = benchDelay
		}
		if delay > 0 && delay <= 10*time.Second {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if bench {
			if _, err := io.Copy(io.Discard, io.LimitReader(r.Body, 1<<20)); err != nil {
				http.Error(w, "body error", 400)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(benchStatus)
			io.WriteString(w, "ok\n")
			return
		}
		b, e := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if e != nil {
			http.Error(w, "body error", 400)
			return
		}
		status, _ := strconv.Atoi(r.URL.Query().Get("status"))
		if status < 200 || status > 599 {
			status = 200
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"service": os.Getenv("SERVICE_NAME"), "method": r.Method, "path": r.URL.Path, "query": r.URL.RawQuery, "headers": r.Header, "body": string(b)})
		log.Printf("service=%s method=%s path=%s", os.Getenv("SERVICE_NAME"), r.Method, r.URL.Path)
	})
	server := &http.Server{Addr: ":8080", ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	select {
	case err := <-done:
		if err != http.ErrServerClosed {
			log.Fatal(err)
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			server.Close()
		}
		if err := <-done; err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}
}
