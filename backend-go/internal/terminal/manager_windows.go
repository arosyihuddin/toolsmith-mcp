//go:build windows

package terminal

import (
	"net/http"
)

type Manager struct{}

func NewManager(string) *Manager { return &Manager{} }
func (*Manager) ServeSocket(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "interactive PTY terminals are not supported on Windows yet", http.StatusNotImplemented)
}
func (*Manager) ServeAPI(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "interactive PTY terminals are not supported on Windows yet", http.StatusNotImplemented)
}
func (*Manager) DisposeAll() {}
