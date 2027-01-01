//go:build windows

package cli

// Termux service-daemon detection is not used on Windows. Keep the shared
// CLI package buildable without relying on Unix-only process signaling.
func processAlive(int) bool {
	return false
}
