package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNewUsesReleaseAPIURLFromEnvironment(t *testing.T) {
	want := "http://127.0.0.1:12345/releases/latest"
	t.Setenv("TOOLSMITH_RELEASE_API_URL", want)
	if got := New(Options{}).opts.APIURL; got != want {
		t.Fatalf("APIURL=%q, want %q", got, want)
	}
	if got := New(Options{APIURL: "http://127.0.0.1:54321/custom"}).opts.APIURL; got != "http://127.0.0.1:54321/custom" {
		t.Fatalf("explicit APIURL was overridden: %q", got)
	}
}

func TestInitialInstallPrintsSetupTokenOnlyWhenConfigIsCreated(t *testing.T) {
	home := t.TempDir()
	var stdout bytes.Buffer
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "darwin", GOARCH: "arm64", Stdout: &stdout})
	if err := app.ensureDirectories(); err != nil {
		t.Fatal(err)
	}
	app.printInitialSetup()
	config, err := LoadConfig(app.configFile())
	if err != nil {
		t.Fatal(err)
	}
	if config.Security.APIToken == "" || !strings.Contains(stdout.String(), config.Security.APIToken) {
		t.Fatalf("first install did not display generated setup token")
	}
	for _, want := range []string{"Console/setup URL: http://127.0.0.1:48765/", "MCP endpoint: http://127.0.0.1:48765/mcp"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("first install output missing %q", want)
		}
	}
	stdout.Reset()
	second := New(Options{Home: app.root(), UserHome: home, GOOS: "darwin", GOARCH: "arm64", Stdout: &stdout})
	if err := second.ensureDirectories(); err != nil {
		t.Fatal(err)
	}
	second.printInitialSetup()
	if strings.Contains(stdout.String(), "Setup token:") || strings.Contains(stdout.String(), config.Security.APIToken) {
		t.Fatalf("existing config token was printed during update/reinstall")
	}
}

func TestTokenShowAndRotatePreserveConfigAndRestartRunningService(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".toolsmith")
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "config.yml")
	original := "server:\n  host: 127.0.0.1\n  port: 48765\nsecurity:\n  api_token: original-test-token\n  encryption_key: keep-encryption-key\noauth:\n  public_url: https://example.test\ncustom:\n  keep: true\n"
	if err := os.WriteFile(configPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	restarts := filepath.Join(home, "restarts")
	systemctl := filepath.Join(home, "systemctl")
	script := "#!/bin/sh\ncase \"$*\" in\n  '--user is-active --quiet toolsmith.service') exit 0 ;;\n  '--user restart toolsmith.service') echo restarted >> '" + restarts + "'; exit 0 ;;\nesac\nexit 1\n"
	if err := os.WriteFile(systemctl, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	app := New(Options{Home: root, UserHome: home, GOOS: "linux", GOARCH: "amd64", Systemctl: systemctl, Stdout: &stdout})
	if err := app.Run(context.Background(), []string{"token"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "original-test-token") {
		t.Fatal("token command did not display current token")
	}
	stdout.Reset()
	if err := app.Run(context.Background(), []string{"token", "--rotate"}); err != nil {
		t.Fatal(err)
	}
	updated, err := LoadConfig(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Security.APIToken == "" || updated.Security.APIToken == "original-test-token" {
		t.Fatal("token was not rotated")
	}
	if !strings.Contains(stdout.String(), updated.Security.APIToken) || !strings.Contains(stdout.String(), "connectors must be set up again") {
		t.Fatal("rotation output must show the new token and connector warning")
	}
	if _, err := os.Stat(restarts); err != nil {
		t.Fatal("running service was not restarted")
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"keep-encryption-key", "https://example.test", "keep: true"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("rotation lost config value %q", want)
		}
	}
	info, err := os.Stat(configPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config permissions changed: %v %v", info, err)
	}
}

func TestTokenCommandRejectsInvalidArguments(t *testing.T) {
	app := New(Options{Home: t.TempDir(), UserHome: t.TempDir(), GOOS: "darwin"})
	if err := app.Run(context.Background(), []string{"token", "--bad"}); err == nil || !strings.Contains(err.Error(), "usage: toolsmith token") {
		t.Fatalf("expected token usage error, got %v", err)
	}
}

func TestSubcommandHelpArgumentsSucceedWithoutExecutingCommands(t *testing.T) {
	commands := []struct {
		name string
		want string
	}{
		{"install", "toolsmith install"},
		{"update", "toolsmith update [--nightly]"},
		{"rollback", "toolsmith rollback"},
		{"start", "toolsmith start"},
		{"stop", "toolsmith stop"},
		{"restart", "toolsmith restart"},
		{"status", "toolsmith status"},
		{"logs", "toolsmith logs"},
		{"token", "toolsmith token [--rotate]"},
		{"uninstall", "toolsmith uninstall [--purge]"},
		{"version", "toolsmith version"},
	}
	for _, command := range commands {
		for _, arg := range []string{"--help", "-h", "help"} {
			t.Run(command.name+"/"+arg, func(t *testing.T) {
				var stdout bytes.Buffer
				app := New(Options{Home: t.TempDir(), UserHome: t.TempDir(), GOOS: "darwin", Stdout: &stdout})
				if err := app.Run(context.Background(), []string{command.name, arg}); err != nil {
					t.Fatalf("help returned error: %v", err)
				}
				if !strings.Contains(stdout.String(), command.want) || !strings.Contains(stdout.String(), "--help") {
					t.Fatalf("unexpected help output: %q", stdout.String())
				}
			})
		}
	}
}

func TestVerifySHA256SUMS(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "asset.tar.gz")
	manifest := filepath.Join(dir, "SHA256SUMS")
	payload := []byte("release payload")
	if err := os.WriteFile(archive, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	if err := os.WriteFile(manifest, []byte(hex.EncodeToString(digest[:])+"  asset.tar.gz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifySHA256SUMS(manifest, archive, "asset.tar.gz"); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	if err := os.WriteFile(manifest, []byte(strings.Repeat("0", 64)+"  asset.tar.gz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifySHA256SUMS(manifest, archive, "asset.tar.gz"); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("tampered digest accepted: %v", err)
	}
}

func TestExtractArchiveRejectsTraversal(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "bad.tar.gz")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o600, Size: 1}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	_ = gz.Close()
	_ = file.Close()
	if err := extractArchive(archive, t.TempDir()); err == nil {
		t.Fatal("archive path traversal was accepted")
	}
}

func TestUpdateVerifiesReleaseAndPreservesConfig(t *testing.T) {
	payload := releaseArchive(t, "0.13.7", "v0.13.7", "new-binary")
	app, server, home, root := testReleaseApp(t, payload, false)
	defer server.Close()
	if err := app.update(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(app.binaryPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-binary" {
		t.Fatalf("binary=%q", got)
	}
	previous, err := os.ReadFile(app.binaryPath() + ".previous")
	if err != nil {
		t.Fatal(err)
	}
	if string(previous) != "old-binary" {
		t.Fatalf("previous=%q", previous)
	}
	config, err := os.ReadFile(app.configFile())
	if err != nil {
		t.Fatal(err)
	}
	if string(config) != "keep-this-config\n" {
		t.Fatalf("config changed: %q", config)
	}
	ui, err := os.ReadFile(filepath.Join(app.appDir(), "ui", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(ui) != "new-ui" {
		t.Fatalf("ui=%q", ui)
	}
	oldUI, err := os.ReadFile(filepath.Join(app.appDir(), "ui.previous", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(oldUI) != "old-ui" {
		t.Fatalf("previous UI=%q", oldUI)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "toolsmith")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "systemd", "user", serviceName)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal(err)
	}
	if err := app.rollback(); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	rolledBack, err := os.ReadFile(app.binaryPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(rolledBack) != "old-binary" {
		t.Fatalf("rollback binary=%q", rolledBack)
	}
	rolledUI, err := os.ReadFile(filepath.Join(app.appDir(), "ui", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rolledUI) != "old-ui" {
		t.Fatalf("rollback UI=%q", rolledUI)
	}
	metadata, err := os.ReadFile(filepath.Join(app.appDir(), "release.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(metadata), "0.13.6") {
		t.Fatalf("rollback metadata=%q", metadata)
	}
}

func TestUpdateRejectsChecksumBeforeReplacingBinary(t *testing.T) {
	payload := releaseArchive(t, "0.13.7", "v0.13.7", "attacker-binary")
	app, server, _, _ := testReleaseApp(t, payload, true)
	defer server.Close()
	if err := app.update(context.Background(), false); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("expected checksum failure, got %v", err)
	}
	got, err := os.ReadFile(app.binaryPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "old-binary" {
		t.Fatalf("installed binary changed after failed verification: %q", got)
	}
}

func TestLoadConfigAndApplyConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, []byte("server:\n  host: 127.0.0.2\n  port: 48766\n  path: /mcp-go\noauth:\n  public_url: https://toolsmith.example\nsecurity:\n  api_token: token-from-config\n  encryption_key: encryption-key-32-bytes-long-xxxx\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"MCP_HTTP_HOST", "MCP_HTTP_PORT", "MCP_HTTP_PATH", "MCP_PUBLIC_URL", "TOOLSMITH_API_TOKEN", "TOOLSMITH_ENCRYPTION_KEY"} {
		old, existed := os.LookupEnv(key)
		_ = os.Unsetenv(key)
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(key, old)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
	t.Setenv("MCP_HTTP_HOST", "0.0.0.0")
	if err := ApplyConfig(path); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"MCP_HTTP_HOST": "0.0.0.0", "MCP_HTTP_PORT": "48766", "MCP_HTTP_PATH": "/mcp-go", "MCP_PUBLIC_URL": "https://toolsmith.example", "TOOLSMITH_API_TOKEN": "token-from-config"} {
		if got := os.Getenv(key); got != want {
			t.Errorf("%s=%q, want %q", key, got, want)
		}
	}
}

func TestTermuxNameserversReadsResolvConfAndFallsBack(t *testing.T) {
	prefix := t.TempDir()
	resolv := filepath.Join(prefix, "etc", "resolv.conf")
	if err := os.MkdirAll(filepath.Dir(resolv), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resolv, []byte("# generated\nsearch local\nnameserver 9.9.9.9\nnameserver 2001:4860:4860::8888 # ipv6\ninvalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(termuxNameservers(resolv), ","); got != "9.9.9.9,2001:4860:4860::8888" {
		t.Fatalf("nameservers=%s", got)
	}
	if got := strings.Join(termuxNameservers(filepath.Join(prefix, "missing")), ","); got != "8.8.8.8,1.1.1.1" {
		t.Fatalf("fallback=%s", got)
	}
	if err := os.WriteFile(resolv, []byte("search empty\n# no nameserver\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(termuxNameservers(resolv), ","); got != "8.8.8.8,1.1.1.1" {
		t.Fatalf("empty fallback=%s", got)
	}
}

func TestNewUsesTermuxResolverFromPrefix(t *testing.T) {
	prefix := t.TempDir()
	if err := os.MkdirAll(filepath.Join(prefix, "etc"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prefix, "etc", "resolv.conf"), []byte("nameserver 9.9.9.9\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app := New(Options{GOOS: "android", Prefix: prefix})
	transport, ok := app.opts.HTTPClient.Transport.(*http.Transport)
	if !ok || transport.DialContext == nil {
		t.Fatal("Termux HTTP client has no custom DNS dialer")
	}
	desktop := New(Options{GOOS: "linux", Prefix: prefix})
	if desktop.opts.HTTPClient.Transport != nil {
		t.Fatal("desktop HTTP client unexpectedly overrides the default transport/DNS")
	}
}

func TestNewDetectsTermuxPrefixEnvironment(t *testing.T) {
	prefix := t.TempDir()
	if err := os.MkdirAll(filepath.Join(prefix, "etc"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prefix, "etc", "resolv.conf"), []byte("nameserver 1.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", prefix)
	app := New(Options{GOOS: "android"})
	if !app.isTermux() {
		t.Fatal("PREFIX environment did not enable Termux detection")
	}
	transport, ok := app.opts.HTTPClient.Transport.(*http.Transport)
	if !ok || transport.DialContext == nil {
		t.Fatal("PREFIX environment did not configure the Termux DNS resolver")
	}
}

func TestSelectNightlyTagSkipsInvalidDraftAndStable(t *testing.T) {
	releases := []release{{TagName: "v9.0.0-nightly.99", Draft: true, Prerelease: true}, {TagName: "main", Prerelease: true}, {TagName: "v9.0.0"}, {TagName: "v0.13.8-nightly.17", Prerelease: true}, {TagName: "v0.13.8-nightly.16", Prerelease: true}}
	got, err := selectNightlyTag(releases)
	if err != nil || got != "v0.13.8-nightly.17" {
		t.Fatalf("selected=%q err=%v", got, err)
	}
	if _, err := selectNightlyTag([]release{{TagName: "v1.0.0"}, {TagName: "bad", Prerelease: true}}); err == nil {
		t.Fatal("expected missing nightly error")
	}
}

func TestUpdateRejectsUnknownFlags(t *testing.T) {
	if err := New(Options{}).Run(context.Background(), []string{"update", "--fast"}); err == nil || !strings.Contains(err.Error(), "unknown flags") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNormalizeReleaseTag(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "0.13.7", want: "v0.13.7"},
		{input: "v0.13.7", want: "v0.13.7"},
		{input: "0.13.8-nightly.9", want: "v0.13.8-nightly.9"},
		{input: "v0.13.8-nightly.9", want: "v0.13.8-nightly.9"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := normalizeReleaseTag(tt.input)
			if err != nil || got != tt.want {
				t.Fatalf("normalizeReleaseTag(%q) = %q, %v; want %q", tt.input, got, err, tt.want)
			}
		})
	}
	for _, input := range []string{"", "main", "0.13", "v1.2", "v1.2.3-", "1.2.3+build", "01.2.3", "v1.x.0", "v1.2.3-nightly..9"} {
		if got, err := normalizeReleaseTag(input); err == nil {
			t.Errorf("invalid version %q accepted as %q", input, got)
		}
	}
}

func TestInstallSpecificVersionDowngradesAndPreservesUserFiles(t *testing.T) {
	payload := releaseArchive(t, "0.13.7", "v0.13.7", "downgraded-binary")
	app, server, _, _ := testReleaseApp(t, payload, false)
	defer server.Close()
	if err := os.MkdirAll(app.dataDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.dataDir(), "user-data.db"), []byte("keep-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.appDir(), "release.json"), []byte("{\"version\":\"0.13.8-nightly.9\",\"commit\":\"newer\",\"ref\":\"v0.13.8-nightly.9\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.Run(context.Background(), []string{"install", "0.13.7"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(app.binaryPath())
	if err != nil || string(got) != "downgraded-binary" {
		t.Fatalf("binary=%q err=%v", got, err)
	}
	config, err := os.ReadFile(app.configFile())
	if err != nil || string(config) != "keep-this-config\n" {
		t.Fatalf("config=%q err=%v", config, err)
	}
	data, err := os.ReadFile(filepath.Join(app.dataDir(), "user-data.db"))
	if err != nil || string(data) != "keep-data" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	previous, err := os.ReadFile(app.binaryPath() + ".previous")
	if err != nil || string(previous) != "old-binary" {
		t.Fatalf("previous=%q err=%v", previous, err)
	}
}

func TestInstallSpecificNightlyVersion(t *testing.T) {
	payload := releaseArchive(t, "0.13.8-nightly.9", "v0.13.8-nightly.9", "nightly-binary")
	app, server, _, _ := testReleaseApp(t, payload, false)
	defer server.Close()
	if err := app.Run(context.Background(), []string{"install", "v0.13.8-nightly.9"}); err != nil {
		t.Fatal(err)
	}
	info, err := app.readInstalledRelease()
	if err != nil {
		t.Fatal(err)
	}
	if info.Ref != "v0.13.8-nightly.9" || info.Version != "0.13.8-nightly.9" {
		t.Fatalf("installed release metadata=%+v", info)
	}
	binary, err := os.ReadFile(app.binaryPath())
	if err != nil || string(binary) != "nightly-binary" {
		t.Fatalf("binary=%q err=%v", binary, err)
	}
}

func TestInstallRejectsInvalidVersionBeforeNetworkOrMutation(t *testing.T) {
	home := t.TempDir()
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "darwin", GOARCH: "arm64"})
	if err := app.Run(context.Background(), []string{"install", "v0.13"}); err == nil || !strings.Contains(err.Error(), "invalid version") {
		t.Fatalf("invalid version was not rejected: %v", err)
	}
	if _, err := os.Stat(app.root()); !os.IsNotExist(err) {
		t.Fatalf("invalid version mutated installation directory: %v", err)
	}
}

func TestLegacyInstallUpdateMigratesBinaryAndRollbackLayout(t *testing.T) {
	payload := releaseArchive(t, "0.13.9", "v0.13.9", "new-binary")
	app, server, _, _ := testReleaseApp(t, payload, false)
	defer server.Close()

	// Recreate the exact legacy 0.13.8 layout: only toolsmith-go exists and
	// its .previous file contains the version preceding 0.13.8.
	if err := os.Remove(app.binaryPath()); err != nil {
		t.Fatal(err)
	}
	legacy := app.legacyBinaryPath()
	if err := os.WriteFile(legacy, []byte("legacy-0.13.8"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy+".previous", []byte("legacy-0.13.7"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.unitPath(), []byte("[Service]\nExecStart="+legacy+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := app.Run(context.Background(), []string{"update"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(app.binaryPath())
	if err != nil || string(got) != "new-binary" {
		t.Fatalf("canonical binary=%q err=%v", got, err)
	}
	previous, err := os.ReadFile(app.binaryPath() + ".previous")
	if err != nil || string(previous) != "legacy-0.13.8" {
		t.Fatalf("migrated rollback binary=%q err=%v", previous, err)
	}
	for _, path := range []string{legacy, legacy + ".previous"} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("legacy path %s remains: %v", path, err)
		}
	}
	unit, err := os.ReadFile(app.unitPath())
	if err != nil || !strings.Contains(string(unit), "ExecStart="+app.binaryPath()) || strings.Contains(string(unit), "toolsmith-go") {
		t.Fatalf("service unit was not migrated: %s err=%v", unit, err)
	}
	if err := app.rollback(); err != nil {
		t.Fatal(err)
	}
	rolledBack, err := os.ReadFile(app.binaryPath())
	if err != nil || string(rolledBack) != "legacy-0.13.8" {
		t.Fatalf("rollback binary=%q err=%v", rolledBack, err)
	}
	if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rollback recreated legacy executable: %v", err)
	}
}

func TestRollbackFromUnmigratedLegacyLayout(t *testing.T) {
	home := t.TempDir()
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "linux", GOARCH: "amd64", SystemdRoot: filepath.Join(home, "systemd-running"), Systemctl: filepath.Join(home, "systemctl")})
	if err := os.MkdirAll(app.binDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app.appDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		app.legacyBinaryPath():               "legacy-current",
		app.legacyBinaryPath() + ".previous": "legacy-previous",
	} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(app.unitDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.unitPath(), []byte("ExecStart="+app.legacyBinaryPath()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app.opts.SystemdRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.opts.Systemctl, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := app.rollback(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(app.binaryPath())
	if err != nil || string(got) != "legacy-previous" {
		t.Fatalf("rollback binary=%q err=%v", got, err)
	}
	unit, err := os.ReadFile(app.unitPath())
	if err != nil || !strings.Contains(string(unit), "ExecStart="+app.binaryPath()) || strings.Contains(string(unit), "toolsmith-go") {
		t.Fatalf("rollback did not migrate service unit: %s err=%v", unit, err)
	}
	if _, err := os.Stat(app.legacyBinaryPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy binary remains after rollback: %v", err)
	}
}

func TestUninstallRemovesBothLegacyAndCanonicalBinaryNames(t *testing.T) {
	home := t.TempDir()
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "darwin", GOARCH: "arm64"})
	if err := os.MkdirAll(app.binDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{app.binaryPath(), app.binaryPath() + ".previous", app.legacyBinaryPath(), app.legacyBinaryPath() + ".previous"} {
		if err := os.WriteFile(path, []byte("binary"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.uninstall(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(app.binDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("binary directory remains: %v", err)
	}
}

func TestCanonicalInstalledBinaryNames(t *testing.T) {
	for _, tc := range []struct{ goos, want string }{
		{"linux", "toolsmith"}, {"android", "toolsmith"}, {"darwin", "toolsmith"}, {"windows", "toolsmith.exe"},
	} {
		app := New(Options{GOOS: tc.goos, UserHome: t.TempDir()})
		if got := app.installedBinaryName(); got != tc.want {
			t.Errorf("%s installed binary = %q, want %q", tc.goos, got, tc.want)
		}
	}
}

type testPayload struct {
	archive     []byte
	assetName   string
	badChecksum bool
}

func releaseArchive(t *testing.T, version, ref, binary string) testPayload {
	t.Helper()
	asset := fmt.Sprintf("toolsmith_%s_linux_amd64.tar.gz", version)
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	tw := tar.NewWriter(gz)
	entries := map[string]string{"toolsmith": binary, "ui/index.html": "new-ui", "release.json": fmt.Sprintf("{\"version\":%q,\"commit\":\"abcdef123456\",\"ref\":%q}\n", version, ref)}
	for name, value := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(value))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return testPayload{archive: buffer.Bytes(), assetName: asset}
}
func testReleaseApp(t *testing.T, payload testPayload, badChecksum bool) (*App, *httptest.Server, string, string) {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(home, ".toolsmith")
	app := New(Options{Home: root, UserHome: home, SystemdRoot: filepath.Join(home, "systemd-running"), GOOS: "linux", GOARCH: "amd64", Systemctl: filepath.Join(home, "systemctl")})
	if err := os.MkdirAll(app.binDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(app.appDir(), "ui"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app.configDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.binaryPath(), []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.appDir(), "ui", "index.html"), []byte("old-ui"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.configFile(), []byte("keep-this-config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.appDir(), "release.json"), []byte("{\"version\":\"0.13.6\",\"commit\":\"oldcommit\",\"ref\":\"v0.13.6\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app.unitDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.unitPath(), []byte("[Service]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app.opts.SystemdRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.opts.Systemctl, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload.archive)
	sum := hex.EncodeToString(digest[:])
	if badChecksum {
		sum = strings.Repeat("0", 64)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release", "/release/tags/" + "v" + strings.TrimSuffix(strings.TrimPrefix(strings.Split(payload.assetName, "_")[1], "v"), "_linux_amd64.tar.gz"):
			tag := "v" + strings.TrimSuffix(strings.Split(payload.assetName, "_")[1], "_linux_amd64.tar.gz")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(release{TagName: tag, Prerelease: strings.Contains(tag, "-"), Assets: []releaseAsset{{Name: payload.assetName, URL: "http://" + r.Host + "/asset"}, {Name: "SHA256SUMS", URL: "http://" + r.Host + "/sums"}}})
		case "/asset":
			_, _ = w.Write(payload.archive)
		case "/sums":
			fmt.Fprintf(w, "%s  %s\n", sum, payload.assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	app.opts.APIURL = server.URL + "/release"
	app.opts.HTTPClient = server.Client()
	return app, server, home, root
}

func TestInstallBundleWindowsDoesNotRequireSystemd(t *testing.T) {
	bundle := t.TempDir()
	if err := os.WriteFile(filepath.Join(bundle, "toolsmith.exe"), []byte("windows-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bundle, "ui"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "ui", "index.html"), []byte("windows-ui"), 0o644); err != nil {
		t.Fatal(err)
	}
	metadata := `{"version":"0.13.7","commit":"abcdef123456","ref":"v0.13.7"}`
	if err := os.WriteFile(filepath.Join(bundle, "release.json"), []byte(metadata), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "windows", GOARCH: "amd64"})
	if err := app.installBundle(bundle); err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(app.binaryPath())
	if err != nil || string(binary) != "windows-binary" {
		t.Fatalf("binary=%q err=%v", binary, err)
	}
	launcher, err := os.ReadFile(filepath.Join(app.binDir(), "toolsmith.cmd"))
	if err != nil || !strings.Contains(string(launcher), "toolsmith.exe") {
		t.Fatalf("launcher=%q err=%v", launcher, err)
	}
	if _, err := os.Stat(app.unitPath()); !os.IsNotExist(err) {
		t.Fatalf("Windows installer created a systemd unit: %v", err)
	}
	if err := app.status(); err != nil {
		t.Fatalf("status should not call systemd: %v", err)
	}
	if err := app.uninstall(false); err != nil {
		t.Fatalf("uninstall should not call systemd: %v", err)
	}
	if _, err := os.Stat(app.configFile()); err != nil {
		t.Fatalf("config should be preserved: %v", err)
	}
}

func TestInstallBundleDarwinDoesNotRequireSystemd(t *testing.T) {
	bundle := t.TempDir()
	if err := os.WriteFile(filepath.Join(bundle, "toolsmith"), []byte("darwin-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(bundle, "ui"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "ui", "index.html"), []byte("darwin-ui"), 0o644); err != nil {
		t.Fatal(err)
	}
	metadata := `{"version":"0.13.7","commit":"abcdef123456","ref":"v0.13.7"}`
	if err := os.WriteFile(filepath.Join(bundle, "release.json"), []byte(metadata), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("SHELL", "/bin/zsh")
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "darwin", GOARCH: "arm64"})
	if err := app.installBundle(bundle); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(app.binaryPath()); err != nil {
		t.Fatalf("binary missing: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".local", "bin", "toolsmith")); err != nil {
		t.Fatalf("launcher missing: %v", err)
	}
	if _, err := os.Stat(app.unitPath()); !os.IsNotExist(err) {
		t.Fatalf("macOS installer created a systemd unit: %v", err)
	}
	if err := app.serviceCommand("start"); err == nil || !strings.Contains(err.Error(), "Linux only") {
		t.Fatalf("expected Linux-only service limitation, got %v", err)
	}
}

func TestInstallBundleCreatesUserServiceAndLauncher(t *testing.T) {
	payload := releaseArchive(t, "0.13.7", "v0.13.7", "fresh-binary")
	bundle := t.TempDir()
	archivePath := filepath.Join(t.TempDir(), "release.tar.gz")
	if err := os.WriteFile(archivePath, payload.archive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractArchive(archivePath, bundle); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "bun"), []byte("bundled-bun-runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ast-grep", "gh"} {
		if err := os.WriteFile(filepath.Join(bundle, name), []byte("bundled-"+name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	t.Setenv("SHELL", "/bin/bash")
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, SystemdRoot: filepath.Join(home, "systemd-running"), GOOS: "linux", GOARCH: "amd64", Systemctl: filepath.Join(home, "systemctl")})
	if err := os.MkdirAll(app.opts.SystemdRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.opts.Systemctl, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := app.installBundle(bundle); err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(app.binaryPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(binary) != "fresh-binary" {
		t.Fatalf("binary=%q", binary)
	}
	bun, err := os.ReadFile(filepath.Join(app.binDir(), "bun"))
	if err != nil || string(bun) != "bundled-bun-runtime" {
		t.Fatalf("bundled Bun=%q err=%v", bun, err)
	}
	for _, name := range []string{"ast-grep", "gh"} {
		got, err := os.ReadFile(filepath.Join(app.binDir(), name))
		if err != nil || string(got) != "bundled-"+name {
			t.Fatalf("bundled %s=%q err=%v", name, got, err)
		}
	}
	if _, err := os.Stat(app.unitPath()); err != nil {
		t.Fatal(err)
	}
	pathConfig, err := os.ReadFile(filepath.Join(home, ".bashrc"))
	if err != nil || !strings.Contains(string(pathConfig), "$HOME/.local/bin") {
		t.Fatalf("PATH config=%q err=%v", pathConfig, err)
	}
	for _, name := range []string{"ast-grep", "gh"} {
		link := filepath.Join(home, ".local", "bin", name)
		if target, err := os.Readlink(link); err != nil || target != filepath.Join(app.binDir(), name) {
			t.Fatalf("%s PATH link=%q err=%v", name, target, err)
		}
	}
	link := filepath.Join(home, ".local", "bin", "toolsmith")
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(app.binDir(), "toolsmith") {
		t.Fatalf("launcher symlink=%q err=%v", target, err)
	}
	config, err := os.ReadFile(app.configFile())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), "api_token:") {
		t.Fatalf("config missing api token: %s", config)
	}
}

func TestEnsureTermuxBunInstallsPackageWhenMissing(t *testing.T) {
	dir := t.TempDir()
	bunPath := filepath.Join(dir, "bun")
	pkgPath := filepath.Join(dir, "pkg")
	pkgScript := "#!/bin/sh\n/bin/ln -sf /bin/true '" + bunPath + "'\n"
	if err := os.WriteFile(pkgPath, []byte(pkgScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if err := ensureTermuxBun(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bunPath); err != nil {
		t.Fatalf("Termux Bun package was not installed: %v", err)
	}
}

func TestEnsureTermuxPackageInstallsAndVerifies(t *testing.T) {
	dir := t.TempDir()
	pkgPath := filepath.Join(dir, "pkg")
	binaryPath := filepath.Join(dir, "gh")
	script := `#!/bin/sh
if [ "$1" = install ]; then /bin/ln -sf /bin/true "` + binaryPath + `"; fi
`
	if err := os.WriteFile(pkgPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if err := ensureTermuxPackage("gh"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(binaryPath); err != nil {
		t.Fatalf("Termux gh package was not installed: %v", err)
	}
}

func TestTermuxServiceDaemonRunningUsesPIDFile(t *testing.T) {
	prefix := t.TempDir()
	pidFile := filepath.Join(prefix, "var", "run", "service-daemon.pid")
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile, []byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if termuxServiceDaemonRunning(prefix) {
			t.Fatal("Windows process-alive stub must not report Unix daemon detection")
		}
		return
	}
	if !termuxServiceDaemonRunning(prefix) {
		t.Fatal("current process PID should be detected as active daemon")
	}
	if err := os.WriteFile(pidFile, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if termuxServiceDaemonRunning(prefix) {
		t.Fatal("invalid PID file must not be treated as active daemon")
	}
}

func TestWaitForTermuxSupervisorRequiresRunitFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supervise", "ok")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not a fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := waitForTermuxSupervisor(path, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "not a runit FIFO") {
		t.Fatalf("expected invalid FIFO error, got %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := waitForTermuxSupervisor(path, 10*time.Millisecond); err == nil || !strings.Contains(err.Error(), "was not created") {
		t.Fatalf("expected supervisor timeout, got %v", err)
	}
}

func TestTermuxInstallServiceCommandsAndUninstall(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	home := filepath.Join(root, "home")
	bin := filepath.Join(root, "fake-bin")
	calls := filepath.Join(root, "calls.log")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+filepath.Join(prefix, "bin")+":"+os.Getenv("PATH"))
	t.Setenv("PREFIX", prefix)
	t.Setenv("HOME", home)
	t.Setenv("TOOLSMITH_TEST_LOG", calls)
	mock := filepath.Join(bin, "mock-service-tool")
	body := "#!/bin/sh\nname=${0##*/}\nprintf '%s %s SVDIR=%s LOGDIR=%s\\n' \"$name\" \"$*\" \"$SVDIR\" \"$LOGDIR\" >> \"$TOOLSMITH_TEST_LOG\"\nif [ \"$name\" = service-daemon ] && [ \"$1\" = start ]; then mkdir -p \"$SVDIR/toolsmith/supervise\"; /usr/bin/mkfifo \"$SVDIR/toolsmith/supervise/ok\"; fi\nif [ \"$name\" = sv-enable ] && [ ! -p \"$SVDIR/toolsmith/supervise/ok\" ]; then echo 'supervise/ok missing' >&2; exit 1; fi\nif [ \"$name\" = sv ] && [ \"$1\" = status ]; then if [ \"$TOOLSMITH_TEST_STATUS\" = down ]; then echo 'down: toolsmith: normally up'; exit 1; else echo 'run: toolsmith: (pid 123) 1s'; fi; fi\n"
	if err := os.WriteFile(mock, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := "#!/bin/sh\nprintf 'pkg %s\\n' \"$*\" >> \"$TOOLSMITH_TEST_LOG\"\nfor name in sv sv-enable sv-disable tail service-daemon; do /bin/ln -sf \"$TOOLSMITH_TEST_BIN/mock-service-tool\" \"$TOOLSMITH_TEST_BIN/$name\"; done\nmkdir -p \"$PREFIX/share/termux-services\"\nprintf '#!/bin/sh\\n' > \"$PREFIX/share/termux-services/svlogger\"\n"
	t.Setenv("TOOLSMITH_TEST_BIN", bin)
	if err := os.WriteFile(filepath.Join(bin, "pkg"), []byte(pkg), 0o755); err != nil {
		t.Fatal(err)
	}
	bundle := t.TempDir()
	for name, content := range map[string]string{"toolsmith": "#!/bin/sh\necho TOOLSMITH_BINARY_OK\n", "bun": "bun", "gh": "gh", "release.json": `{"version":"0.13.7","commit":"abcdef123456","ref":"v0.13.7"}`} {
		if err := os.WriteFile(filepath.Join(bundle, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(bundle, "ui"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "ui", "index.html"), []byte("ui"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "android", GOARCH: "arm64", Prefix: prefix, Stdout: &stdout, Stderr: &stderr})
	if err := app.installBundle(bundle); err != nil {
		t.Fatal(err)
	}
	commandPath := filepath.Join(prefix, "bin", "toolsmith")
	if target, err := os.Readlink(commandPath); err != nil || target != filepath.Join(app.binDir(), "toolsmith") {
		t.Fatalf("Termux command symlink=%q err=%v", target, err)
	}
	resolved, err := exec.LookPath("toolsmith")
	if err != nil || resolved != commandPath || strings.Contains(os.Getenv("PATH"), app.binDir()) {
		t.Fatalf("toolsmith not resolvable through initial Termux PATH: resolved=%q err=%v PATH=%s", resolved, err, os.Getenv("PATH"))
	}
	if output, err := exec.Command("toolsmith", "version").CombinedOutput(); err != nil || !strings.Contains(string(output), "TOOLSMITH_BINARY_OK") {
		t.Fatalf("toolsmith command did not execute through Termux PATH: output=%s err=%v", output, err)
	}
	if err := app.configureTermuxLauncher(); err != nil {
		t.Fatalf("launcher setup is not idempotent: %v", err)
	}
	if !strings.Contains(stdout.String(), "SERVICE VERIFICATION: RUNNING") || !strings.Contains(stdout.String(), "run: toolsmith:") {
		t.Fatalf("missing real service status verification: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "ast_grep and ast_edit are unavailable on Termux") {
		t.Fatalf("ast-grep limitation not reported: %s", stdout.String())
	}
	t.Setenv("TOOLSMITH_TEST_STATUS", "down")
	if err := app.configureTermuxService(); err == nil || !strings.Contains(err.Error(), "sv status toolsmith") {
		t.Fatalf("down service must fail verification: %v", err)
	}
	if !strings.Contains(stdout.String(), "down: toolsmith:") || !strings.Contains(stderr.String(), "SERVICE VERIFICATION: FAILED") {
		t.Fatalf("failed status must be visible, stdout=%s stderr=%s", stdout.String(), stderr.String())
	}
	t.Setenv("TOOLSMITH_TEST_STATUS", "")
	for _, file := range []string{filepath.Join(app.termuxServiceDir(), "run"), filepath.Join(app.termuxServiceDir(), "log", "run")} {
		if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("service script %s missing/not executable: %v", file, err)
		}
	}
	logRun, err := os.ReadFile(filepath.Join(app.termuxServiceDir(), "log", "run"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logRun), filepath.Join(prefix, "share", "termux-services", "svlogger")) {
		t.Fatalf("unexpected logger run script: %s", logRun)
	}
	run, err := os.ReadFile(filepath.Join(app.termuxServiceDir(), "run"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"TOOLSMITH_CONFIG=", "TOOLSMITH_DATA_DIR=", "exec '" + app.binaryPath() + "'"} {
		if !strings.Contains(string(run), want) {
			t.Errorf("run script missing %q: %s", want, run)
		}
	}
	for _, command := range []string{"start", "stop", "restart", "status", "logs"} {
		if err := app.serviceCommand(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	callsData, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pkg install -y termux-services runit", "service-daemon start", "sv-enable toolsmith", "sv up toolsmith", "sv down toolsmith", "sv restart toolsmith", "sv status toolsmith", "tail -n 100 -F " + app.termuxLogDir() + "/current", "SVDIR=" + filepath.Join(prefix, "var", "service"), "LOGDIR=" + filepath.Join(prefix, "var", "log")} {
		if !strings.Contains(string(callsData), want) {
			t.Errorf("service calls missing %q: %s", want, callsData)
		}
	}
	if err := app.uninstall(false); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{app.termuxServiceDir(), app.termuxLogDir()} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("uninstall left %s: %v", path, err)
		}
	}
	if _, err := os.Lstat(commandPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("uninstall left Termux command symlink: %v", err)
	}
	if resolved, err := exec.LookPath("toolsmith"); err == nil && resolved == commandPath {
		t.Error("uninstall left toolsmith on PATH")
	}
	if _, err := os.Stat(app.configFile()); err != nil {
		t.Errorf("uninstall should preserve config: %v", err)
	}
}

func TestTermuxInstallFallsBackWhenTermuxServicesUnavailable(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	home := filepath.Join(root, "home")
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("PREFIX", prefix)
	if err := os.WriteFile(filepath.Join(bin, "pkg"), []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	bundle := t.TempDir()
	for name, content := range map[string]string{"toolsmith": "android-binary", "bun": "bun", "gh": "gh", "ast-grep": "ast-grep", "release.json": `{"version":"0.13.7","commit":"abcdef123456","ref":"v0.13.7"}`} {
		if err := os.WriteFile(filepath.Join(bundle, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(bundle, "ui"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "ui", "index.html"), []byte("ui"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	app := New(Options{Home: filepath.Join(home, ".toolsmith"), UserHome: home, GOOS: "android", GOARCH: "arm64", Prefix: prefix, Stdout: &stdout, Stderr: &stderr})
	if err := app.installBundle(bundle); err == nil || !strings.Contains(err.Error(), "Termux service verification failed") {
		t.Fatalf("service setup failure must fail installer verification: %v", err)
	}
	if _, err := os.Stat(app.binaryPath()); err != nil {
		t.Fatalf("binary missing after fallback: %v", err)
	}
	if _, err := os.Stat(filepath.Join(app.termuxServiceDir(), "run")); err != nil {
		t.Fatalf("service script should be ready for later manual enable: %v", err)
	}
	if !strings.Contains(stderr.String(), "SERVICE VERIFICATION: FAILED") || !strings.Contains(stderr.String(), "could not install termux-services") {
		t.Fatalf("manual fallback instructions missing: %s", stderr.String())
	}
	if err := app.serviceCommand("start"); err == nil || !strings.Contains(err.Error(), "pkg install termux-services") {
		t.Fatalf("expected actionable service unavailable error, got %v", err)
	}
}

func TestReleaseAssetHTTPClientUsesLongTimeoutWithoutChangingAPIClient(t *testing.T) {
	base := &http.Client{Timeout: 2 * time.Minute}
	app := New(Options{HTTPClient: base})
	assetClient := app.releaseAssetHTTPClient()
	if assetClient.Timeout != 15*time.Minute {
		t.Fatalf("asset timeout = %s, want 15m", assetClient.Timeout)
	}
	if base.Timeout != 2*time.Minute || app.opts.HTTPClient != base {
		t.Fatalf("release asset timeout changed the shared API client: base=%s", base.Timeout)
	}
}

type timeoutTestError struct{}

func (timeoutTestError) Error() string   { return "simulated timeout" }
func (timeoutTestError) Timeout() bool   { return true }
func (timeoutTestError) Temporary() bool { return true }

func TestIsTimeoutError(t *testing.T) {
	if !isTimeoutError(timeoutTestError{}) {
		t.Fatal("expected timeout error to be recognized")
	}
	if isTimeoutError(errors.New("connection refused")) {
		t.Fatal("non-timeout error was recognized as timeout")
	}
}
