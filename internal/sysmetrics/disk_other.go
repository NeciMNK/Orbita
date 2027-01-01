//go:build !linux

package sysmetrics

// diskUsage is not available on this system.
func diskUsage(string) *usage { return nil }
