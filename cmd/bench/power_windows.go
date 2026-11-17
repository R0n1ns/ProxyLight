//go:build windows

package main

import (
	"fmt"
	"runtime"
	"syscall"
)

// A thread-scoped power request prevents automatic idle sleep only while bench runs.
// Explicit user sleep/lid actions and global power policy are never changed.
func preventIdleSleep() (func(), error) {
	runtime.LockOSThread()
	set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetThreadExecutionState")
	previous, _, err := set.Call(0x80000001)
	if previous == 0 {
		runtime.UnlockOSThread()
		return nil, fmt.Errorf("cannot request awake benchmark host: %w", err)
	}
	return func() { set.Call(previous); runtime.UnlockOSThread() }, nil
}
