//go:build !android

package main

func platformBackgroundWork() func(active bool) { return nil }
