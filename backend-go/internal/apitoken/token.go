// Package apitoken provides a process-wide API token override for live rotation.
// Without an override, each component keeps using its constructor-time token.
package apitoken

import "sync/atomic"

var current atomic.Pointer[string]

func Current(fallback string) string {
	if value := current.Load(); value != nil {
		return *value
	}
	return fallback
}

func Set(token string) {
	value := token
	current.Store(&value)
}

// Clear restores constructor-time token behavior; intended for isolated tests.
func Clear() { current.Store(nil) }
