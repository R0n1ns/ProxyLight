//go:build !windows

package main

func preventIdleSleep() (func(), error) { return func() {}, nil }
