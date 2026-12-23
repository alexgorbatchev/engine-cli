//go:build !linux

package main

// Only Linux has a standard memory-backed directory.
func memoryScratch(string, uint64) string { return "" }
