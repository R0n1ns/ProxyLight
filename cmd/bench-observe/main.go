package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"proxylight/internal/benchdata"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	url := flag.String("url", "http://proxy:9090/metrics", "metrics endpoint")
	out := flag.String("out", "/results/telemetry.jsonl", "output")
	flag.Parse()
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	encoder := json.NewEncoder(f)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			row := map[string]any{"time": time.Now().UTC()}
			resp, err := client.Get(*url)
			if err == nil {
				b, e := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
				resp.Body.Close()
				if e == nil && resp.StatusCode == 200 {
					row["metrics"] = benchdata.Parse(string(b))
				} else {
					row["error"] = fmt.Sprint(e, " status ", resp.StatusCode)
				}
			} else {
				row["error"] = err.Error()
			}
			if err = encoder.Encode(row); err != nil {
				return err
			}
		}
	}
}
