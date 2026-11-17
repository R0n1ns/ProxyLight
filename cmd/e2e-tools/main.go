// e2e-tools installs a checksum-pinned kind binary into the repository cache.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const version = "v0.30.0"

var checksums = map[string]string{
	"windows-amd64": "a75fed2b6964d877461cc145b37e997ac0f59a63bd02a750134ac25378f78ce7",
	"linux-amd64":   "517ab7fc89ddeed5fa65abf71530d90648d9638ef0c4cde22c2c11f8097b8889",
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	platform := runtime.GOOS + "-" + runtime.GOARCH
	expected, ok := checksums[platform]
	if !ok {
		return fmt.Errorf("unsupported E2E tools platform %s", platform)
	}
	path := filepath.Join(".cache", "tools", "kind")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if b, err := os.ReadFile(path); err == nil {
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) == expected {
			fmt.Println(path)
			return nil
		}
	}
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Get("https://github.com/kubernetes-sigs/kind/releases/download/" + version + "/kind-" + platform)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("kind download HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 100<<20))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != expected {
		return fmt.Errorf("kind checksum mismatch")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err = os.WriteFile(path, b, 0755); err != nil {
		return err
	}
	fmt.Println(path)
	return nil
}
