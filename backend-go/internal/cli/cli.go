package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	defaultRepository      = "arosyihuddin/toolsmith-mcp"
	serviceName            = "toolsmith.service"
	binaryName             = "toolsmith"
	releaseDownloadTimeout = 15 * time.Minute
)

type release struct {
	TagName    string         `json:"tag_name"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	Assets     []releaseAsset `json:"assets"`
}
type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}
type releaseInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Ref     string `json:"ref"`
}
type Options struct {
	Home        string
	UserHome    string
	SystemdRoot string
	Repository  string
	APIURL      string
	HTTPClient  *http.Client
	GOOS        string
	GOARCH      string
	Stdout      io.Writer
	Stderr      io.Writer
	Systemctl   string
	Prefix      string
}
type App struct {
	opts       Options
	setupToken string
}

func New(opts Options) *App {
	if opts.UserHome == "" {
		opts.UserHome = userHome()
	}
	if opts.SystemdRoot == "" {
		opts.SystemdRoot = "/run/systemd/system"
	}
	if opts.Home == "" {
		opts.Home = filepath.Join(opts.UserHome, ".toolsmith")
	}
	if opts.Repository == "" {
		opts.Repository = defaultRepository
	}
	if opts.APIURL == "" {
		opts.APIURL = strings.TrimSpace(os.Getenv("TOOLSMITH_RELEASE_API_URL"))
		if opts.APIURL == "" {
			opts.APIURL = "https://api.github.com/repos/" + opts.Repository + "/releases/latest"
		}
	}
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Systemctl == "" {
		opts.Systemctl = "systemctl"
	}
	if opts.Prefix == "" {
		opts.Prefix = os.Getenv("PREFIX")
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = NewHTTPClient(2*time.Minute, opts.GOOS, opts.Prefix)
	}
	return &App{opts: opts}
}

func userHome() string            { home, _ := os.UserHomeDir(); return home }
func (a *App) root() string       { return a.opts.Home }
func (a *App) home() string       { return a.opts.UserHome }
func (a *App) appDir() string     { return filepath.Join(a.root(), "app") }
func (a *App) binDir() string     { return filepath.Join(a.root(), "bin") }
func (a *App) dataDir() string    { return filepath.Join(a.root(), "data") }
func (a *App) configDir() string  { return filepath.Join(a.root(), "config") }
func (a *App) configFile() string { return filepath.Join(a.configDir(), "config.yml") }
func (a *App) unitDir() string    { return filepath.Join(a.home(), ".config", "systemd", "user") }
func (a *App) userBinDir() string { return filepath.Join(a.home(), ".local", "bin") }
func (a *App) binaryFileName() string {
	if a.opts.GOOS == "windows" {
		return binaryName + ".exe"
	}
	return binaryName
}
func (a *App) installedBinaryName() string {
	if a.opts.GOOS == "windows" {
		return binaryName + ".exe"
	}
	return binaryName
}

func (a *App) binaryPath() string { return filepath.Join(a.binDir(), a.installedBinaryName()) }

// legacyBinaryPath identifies installations created before the user-facing
// executable was renamed. It is read only during migration and cleanup.
func (a *App) legacyBinaryPath() string {
	name := binaryName + "-go"
	if a.opts.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(a.binDir(), name)
}

// existingBinaryPath prefers the current layout but still recognizes 0.13.8.
func (a *App) existingBinaryPath() (string, error) {
	if _, err := os.Stat(a.binaryPath()); err == nil {
		return a.binaryPath(), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, err := os.Stat(a.legacyBinaryPath()); err == nil {
		return a.legacyBinaryPath(), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return "", os.ErrNotExist
}
func (a *App) unitPath() string { return filepath.Join(a.unitDir(), serviceName) }
func NewHTTPClient(timeout time.Duration, goos, prefix string) *http.Client {
	if goos != "android" || strings.TrimSpace(prefix) == "" {
		return &http.Client{Timeout: timeout}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if goos == "android" && strings.TrimSpace(prefix) != "" {
		nameservers := termuxNameservers(filepath.Join(prefix, "etc", "resolv.conf"))
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 5 * time.Second}
			var lastErr error
			for _, server := range nameservers {
				conn, err := d.DialContext(ctx, network, net.JoinHostPort(server, "53"))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		}}
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Resolver: resolver}
		transport.DialContext = dialer.DialContext
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

func termuxNameservers(path string) []string {
	data, err := os.ReadFile(path)
	if err == nil {
		var servers []string
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(strings.SplitN(line, "#", 2)[0])
			if len(fields) >= 2 && fields[0] == "nameserver" {
				ip := net.ParseIP(fields[1])
				if ip != nil {
					servers = append(servers, ip.String())
				}
			}
		}
		if len(servers) > 0 {
			return servers
		}
	}
	return []string{"8.8.8.8", "1.1.1.1"}
}

func (a *App) isTermux() bool { return a.opts.GOOS == "android" && a.opts.Prefix != "" }
func (a *App) termuxServiceDir() string {
	return filepath.Join(a.opts.Prefix, "var", "service", "toolsmith")
}
func (a *App) termuxLogDir() string {
	return filepath.Join(a.opts.Prefix, "var", "log", "sv", "toolsmith")
}
func (a *App) termuxServiceAvailable() bool {
	if !a.isTermux() {
		return false
	}
	_, svErr := exec.LookPath("sv")
	_, enableErr := exec.LookPath("sv-enable")
	_, disableErr := exec.LookPath("sv-disable")
	_, loggerErr := os.Stat(filepath.Join(a.opts.Prefix, "share", "termux-services", "svlogger"))
	return svErr == nil && enableErr == nil && disableErr == nil && loggerErr == nil
}

func (a *App) Run(ctx context.Context, args []string) error {
	command := "help"
	if len(args) > 0 {
		command = args[0]
	}
	if len(args) == 2 && isHelpArgument(args[1]) {
		switch command {
		case "install", "update", "rollback", "start", "stop", "restart", "status", "logs", "token", "uninstall", "version":
			a.commandHelp(command)
			return nil
		}
	}
	switch command {
	case "help", "--help", "-h":
		a.help()
	case "version":
		return a.version()
	case "token":
		if len(args) == 1 {
			return a.showToken()
		}
		if len(args) == 2 && args[1] == "--rotate" {
			return a.rotateToken()
		}
		return errors.New("usage: toolsmith token [--rotate]")
	case "install":
		if len(args) == 3 && args[1] == "--bundle" {
			return a.installBundle(args[2])
		}
		if len(args) == 2 {
			tag, err := normalizeReleaseTag(args[1])
			if err != nil {
				return err
			}
			return a.installVersion(ctx, tag)
		}
		if len(args) != 1 {
			return errors.New("usage: toolsmith install [VERSION] | toolsmith install --bundle DIRECTORY")
		}
		return a.install(ctx)
	case "update":
		if len(args) == 1 {
			return a.update(ctx, false)
		}
		if len(args) == 2 && args[1] == "--nightly" {
			return a.update(ctx, true)
		}
		return errors.New("usage: toolsmith update [--nightly] (unknown flags are not supported)")
	case "rollback":
		return a.rollback()
	case "start":
		return a.serviceCommand("start")
	case "stop":
		return a.serviceCommand("stop")
	case "restart":
		return a.serviceCommand("restart")
	case "status":
		return a.status()
	case "logs":
		return a.serviceCommand("logs")
	case "uninstall":
		purge := len(args) > 1 && args[1] == "--purge"
		return a.uninstall(purge)
	case "serve":
		return errors.New("serve is the server entrypoint; invoke toolsmith without a subcommand")
	default:
		a.help()
		return fmt.Errorf("unknown command %q", command)
	}
	return nil
}

func isHelpArgument(arg string) bool {
	return arg == "--help" || arg == "-h" || arg == "help"
}

func (a *App) commandHelp(command string) {
	usage := map[string]string{
		"install":   "toolsmith install [VERSION] | toolsmith install --bundle DIRECTORY",
		"update":    "toolsmith update [--nightly]",
		"rollback":  "toolsmith rollback",
		"start":     "toolsmith start",
		"stop":      "toolsmith stop",
		"restart":   "toolsmith restart",
		"status":    "toolsmith status",
		"logs":      "toolsmith logs",
		"token":     "toolsmith token [--rotate]",
		"uninstall": "toolsmith uninstall [--purge]",
		"version":   "toolsmith version",
	}
	if line, ok := usage[command]; ok {
		fmt.Fprintf(a.opts.Stdout, "Usage: %s\n\nOptions:\n  -h, --help  Show help for %s\n", line, command)
	}
}

func (a *App) help() {
	fmt.Fprintln(a.opts.Stdout, "Toolsmith CLI\n\nUsage:\n  toolsmith install [VERSION]\n  toolsmith install --bundle DIRECTORY\n  toolsmith update [--nightly]\n  toolsmith rollback\n  toolsmith start | stop | restart | status | logs\n  toolsmith token [--rotate]\n  toolsmith uninstall [--purge]\n  toolsmith version\n\n`toolsmith token` shows the current API/setup token; --rotate replaces it and restarts a running service. Existing connectors must be set up again after rotation.\nInstall/update verify release assets against SHA256SUMS before replacing files. User data and config are preserved by default.")
}

func (a *App) printInitialSetup() {
	if a.setupToken == "" {
		return
	}
	config, err := LoadConfig(a.configFile())
	if err != nil {
		return
	}
	host := strings.TrimSpace(config.Server.Host)
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	port := config.Server.Port
	if port < 1 || port > 65535 {
		port = 48765
	}
	setupURL := "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/"
	fmt.Fprintln(a.opts.Stdout, "\nInitial setup (save this token; it is shown only on first install):")
	fmt.Fprintf(a.opts.Stdout, "  Console/setup URL: %s\n  Setup token: %s\n  MCP endpoint: %smcp\n", setupURL, a.setupToken, setupURL)
}

func (a *App) showToken() error {
	config, err := LoadConfig(a.configFile())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("Toolsmith config not found; run: toolsmith install")
		}
		return err
	}
	if strings.TrimSpace(config.Security.APIToken) == "" {
		return errors.New("API token is not configured")
	}
	fmt.Fprintf(a.opts.Stdout, "Current API/setup token: %s\n", config.Security.APIToken)
	return nil
}

func (a *App) rotateToken() error {
	if _, err := os.Stat(a.configFile()); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("Toolsmith config not found; run: toolsmith install")
		}
		return err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Errorf("generate API token: %w", err)
	}
	token := hex.EncodeToString(raw)
	if err := updateAPIToken(a.configFile(), token); err != nil {
		return err
	}
	fmt.Fprintln(a.opts.Stdout, "API/setup token rotated successfully.")
	fmt.Fprintln(a.opts.Stdout, "New API/setup token:", token)
	fmt.Fprintln(a.opts.Stdout, "WARNING: existing connectors must be set up again with the new token.")
	if a.serviceRunning() {
		if a.isTermux() {
			if err := a.termuxServiceCommand("restart"); err != nil {
				return fmt.Errorf("token was rotated but service restart failed: %w", err)
			}
		} else if a.opts.GOOS == "linux" {
			if err := a.systemctl("restart", serviceName); err != nil {
				return fmt.Errorf("token was rotated but service restart failed: %w", err)
			}
		}
		fmt.Fprintln(a.opts.Stdout, "Running Toolsmith service restarted.")
	} else if a.opts.GOOS == "linux" || a.isTermux() {
		fmt.Fprintln(a.opts.Stdout, "Toolsmith service is not running; start it to load the new token.")
	} else {
		fmt.Fprintln(a.opts.Stdout, "Restart the manually running Toolsmith process to load the new token.")
	}
	return nil
}

func (a *App) serviceRunning() bool {
	if a.isTermux() {
		status, err := a.termuxServiceStatus()
		return err == nil && strings.Contains(status, "run:") && !strings.Contains(status, "down:")
	}
	if a.opts.GOOS != "linux" {
		return false
	}
	cmd := exec.Command(a.opts.Systemctl, "--user", "is-active", "--quiet", serviceName)
	return cmd.Run() == nil
}

func (a *App) version() error {
	info, err := a.readInstalledRelease()
	if err != nil {
		return fmt.Errorf("Toolsmith (release metadata unavailable): %w", err)
	}
	fmt.Fprintf(a.opts.Stdout, "Toolsmith %s (%s)\nCommit: %s\n", info.Version, info.Ref, info.Commit)
	return nil
}

func (a *App) status() error {
	if _, err := os.Stat(a.binaryPath()); err != nil {
		return errors.New("Toolsmith is not installed")
	}
	if info, err := a.readInstalledRelease(); err == nil {
		fmt.Fprintf(a.opts.Stdout, "Toolsmith %s (%s)\nCommit: %s\n", info.Version, info.Ref, info.Commit)
	}
	if a.isTermux() {
		return a.termuxServiceCommand("status")
	}
	if a.opts.GOOS != "linux" {
		fmt.Fprintln(a.opts.Stdout, "Installed; no background service is configured on this OS. Run the Toolsmith binary manually.")
		return nil
	}
	return a.systemctl("status", serviceName)
}

func (a *App) serviceCommand(command string) error {
	if a.isTermux() {
		return a.termuxServiceCommand(command)
	}
	if a.opts.GOOS != "linux" {
		return fmt.Errorf("background service commands are supported on Linux only (got %s); run %q manually", a.opts.GOOS, a.binaryPath())
	}
	if command == "logs" {
		return a.runCommand("journalctl", "--user", "-u", serviceName, "-f")
	}
	return a.systemctl(command, serviceName)
}

func (a *App) install(ctx context.Context) error {
	return a.installRelease(ctx, "", false)
}

// installVersion installs the requested release or replaces the current version,
// allowing the same verified path to perform upgrades and downgrades.
func (a *App) installVersion(ctx context.Context, tag string) error {
	_, err := a.existingBinaryPath()
	installed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return a.installRelease(ctx, tag, installed)
}

func (a *App) installRelease(ctx context.Context, tag string, replacing bool) error {
	if a.opts.GOOS == "linux" {
		if err := a.ensureUserManager(); err != nil {
			return err
		}
	}
	if _, err := a.existingBinaryPath(); err == nil && !replacing {
		return errors.New("Toolsmith is already installed; use: toolsmith install VERSION or toolsmith update")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := a.ensureDirectories(); err != nil {
		return err
	}
	stage, info, err := a.downloadRelease(ctx, tag)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Dir(stage))
	if replacing && a.isTermux() && a.termuxServiceAvailable() {
		_ = a.runTermuxCommand("sv", "down", "toolsmith")
	}
	if err := a.installStage(stage, info, replacing); err != nil {
		return err
	}
	if replacing {
		return a.restartAfterRelease(info, "Installed")
	}
	if err := a.configureUserPath(); err != nil {
		return err
	}
	if a.isTermux() {
		if err := a.configureTermuxService(); err != nil {
			return err
		}
	} else if a.opts.GOOS == "linux" {
		if err := a.writeUnit(); err != nil {
			return err
		}
		if err := a.systemctl("daemon-reload"); err != nil {
			return err
		}
		if err := a.systemctl("enable", serviceName); err != nil {
			return err
		}
		if err := a.systemctl("start", serviceName); err != nil {
			return err
		}
	}
	fmt.Fprintf(a.opts.Stdout, "Installed Toolsmith %s. Config and data are in %s.\n", info.Version, a.root())
	a.printInitialSetup()
	if a.opts.GOOS != "linux" && !a.isTermux() {
		fmt.Fprintf(a.opts.Stdout, "No service manager was installed; start it with %q.\n", a.binaryPath())
	}
	return nil
}

func (a *App) installBundle(directory string) error {
	if a.opts.GOOS == "linux" {
		if err := a.ensureUserManager(); err != nil {
			return err
		}
	}
	if _, err := a.existingBinaryPath(); err == nil {
		return errors.New("Toolsmith is already installed; use: toolsmith update")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	stage, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	var info releaseInfo
	data, err := os.ReadFile(filepath.Join(stage, "release.json"))
	if err != nil {
		return fmt.Errorf("bundle release.json: %w", err)
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return err
	}
	if !validTag(info.Ref) || info.Version != strings.TrimPrefix(info.Ref, "v") || strings.TrimSpace(info.Commit) == "" {
		return errors.New("bundle release metadata is invalid")
	}
	if _, err := os.Stat(filepath.Join(stage, a.binaryFileName())); err != nil {
		return errors.New("bundle binary is missing")
	}
	if _, err := os.Stat(filepath.Join(stage, "ui")); err != nil {
		return errors.New("bundle UI directory is missing")
	}
	if err := a.ensureDirectories(); err != nil {
		return err
	}
	if err := a.installStage(stage, info, false); err != nil {
		return err
	}
	if err := a.configureUserPath(); err != nil {
		return err
	}
	if a.isTermux() {
		if err := a.configureTermuxService(); err != nil {
			return err
		}
	} else if a.opts.GOOS == "linux" {
		if err := a.writeUnit(); err != nil {
			return err
		}
		if err := a.systemctl("daemon-reload"); err != nil {
			return err
		}
		if err := a.systemctl("enable", serviceName); err != nil {
			return err
		}
		if err := a.systemctl("start", serviceName); err != nil {
			return err
		}
	}
	fmt.Fprintf(a.opts.Stdout, "Installed Toolsmith %s from verified local bundle.\n", info.Version)
	a.printInitialSetup()
	if a.opts.GOOS != "linux" && !a.isTermux() {
		fmt.Fprintf(a.opts.Stdout, "No service manager was installed; start it with %q.\n", a.binaryPath())
	}
	return nil
}

func (a *App) update(ctx context.Context, nightly bool) error {
	if _, err := a.existingBinaryPath(); err != nil {
		return errors.New("Toolsmith is not installed; run: toolsmith install")
	}
	if !nightly {
		return a.installRelease(ctx, "", true)
	}
	tag, err := a.latestNightlyTag(ctx)
	if err != nil {
		return err
	}
	return a.installRelease(ctx, tag, true)
}

func selectNightlyTag(releases []release) (string, error) {
	for _, rel := range releases {
		if !rel.Draft && rel.Prerelease && validTag(rel.TagName) {
			return rel.TagName, nil
		}
	}
	return "", errors.New("no valid nightly/prerelease release found on GitHub")
}

func (a *App) latestNightlyTag(ctx context.Context) (string, error) {
	apiURL := a.opts.APIURL
	if strings.HasSuffix(apiURL, "/latest") {
		apiURL = strings.TrimSuffix(apiURL, "/latest")
	}
	apiURL = strings.TrimRight(apiURL, "/")
	if !strings.HasSuffix(apiURL, "/releases") {
		apiURL += "/releases"
	}
	if strings.Contains(apiURL, "?") {
		apiURL += "&per_page=100"
	} else {
		apiURL += "?per_page=100"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := a.opts.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch nightly releases: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch nightly releases: HTTP %d", resp.StatusCode)
	}
	var releases []release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&releases); err != nil {
		return "", fmt.Errorf("decode nightly releases: %w", err)
	}
	return selectNightlyTag(releases)
}

func (a *App) restartAfterRelease(info releaseInfo, verb string) error {
	if a.isTermux() {
		if err := a.configureTermuxService(); err != nil {
			return err
		}
		fmt.Fprintf(a.opts.Stdout, "%s Toolsmith to %s.\n", verb, info.Version)
	} else if a.opts.GOOS == "linux" {
		// Rewrite the unit during upgrade so legacy ExecStart paths are migrated.
		if err := a.writeUnit(); err != nil {
			return err
		}
		if err := a.systemctl("daemon-reload"); err != nil {
			return err
		}
		if err := a.systemctl("restart", serviceName); err != nil {
			return err
		}
		fmt.Fprintf(a.opts.Stdout, "%s Toolsmith to %s and restarted %s. Existing config and data were preserved.\n", verb, info.Version, serviceName)
	} else {
		fmt.Fprintf(a.opts.Stdout, "%s Toolsmith to %s. Existing config and data were preserved; restart the manually running process to load the update.\n", verb, info.Version)
	}
	return nil
}

func (a *App) ensureDirectories() error {
	dirs := []string{a.root(), a.appDir(), a.binDir(), a.dataDir(), a.configDir()}
	if a.opts.GOOS == "linux" && !a.isTermux() {
		dirs = append(dirs, a.unitDir())
	}
	if a.opts.GOOS != "windows" {
		dirs = append(dirs, a.userBinDir())
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	created, token, err := a.ensureConfig()
	if err != nil {
		return err
	}
	if created {
		a.setupToken = token
	}
	return nil
}

func (a *App) ensureConfig() (bool, string, error) {
	if _, err := os.Stat(a.configFile()); err == nil {
		return false, "", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, "", err
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return false, "", err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return false, "", err
	}
	apiToken := hex.EncodeToString(token)
	content := fmt.Sprintf("server:\n  host: 127.0.0.1\n  port: 48765\n  path: /mcp\n  transport: http\nsecurity:\n  api_token: %s\n  encryption_key: %s\noauth:\n  public_url: \"\"\n  username: toolsmith\n  password: \"\"\nlogging:\n  level: info\n", apiToken, hex.EncodeToString(key))
	if err := writeAtomic(a.configFile(), []byte(content), 0o600); err != nil {
		return false, "", err
	}
	return true, apiToken, nil
}

func (a *App) configureUserPath() error {
	if a.opts.GOOS == "windows" {
		return nil
	}
	shell := filepath.Base(os.Getenv("SHELL"))
	if a.opts.GOOS == "darwin" && shell == "." {
		shell = "zsh"
	}
	var path, entry string
	switch shell {
	case "bash":
		path = filepath.Join(a.home(), ".bashrc")
		entry = `export PATH="$HOME/.local/bin:$PATH"`
	case "zsh":
		path = filepath.Join(a.home(), ".zshrc")
		entry = `export PATH="$HOME/.local/bin:$PATH"`
	case "fish":
		path = filepath.Join(a.home(), ".config", "fish", "config.fish")
		entry = `fish_add_path "$HOME/.local/bin"`
	default:
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if strings.Contains(string(current), entry) {
		return nil
	}
	content := string(current)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += entry + "\n"
	return os.WriteFile(path, []byte(content), 0o644)
}

func (a *App) ensureUserManager() error {
	if _, err := os.Stat(a.opts.SystemdRoot); err != nil {
		return errors.New("systemd is not running; Toolsmith requires a systemd-based Linux host")
	}
	if err := a.runCommandQuiet(a.opts.Systemctl, "--user", "show-environment"); err != nil {
		return errors.New("systemd user manager is unavailable; enable lingering with: sudo loginctl enable-linger \"$USER\"")
	}
	return nil
}

func (a *App) writeUnit() error {
	unit := fmt.Sprintf("[Unit]\nDescription=Toolsmith MCP Server (user)\nAfter=network.target\n\n[Service]\nType=simple\nWorkingDirectory=%s\nEnvironment=NODE_ENV=production\nEnvironment=TOOLSMITH_CONFIG=%s\nEnvironment=TOOLSMITH_DATA_DIR=%s\nEnvironment=TOOLSMITH_UI_DIR=%s\nEnvironment=TOOLSMITH_DEFAULT_CWD=%s\nEnvironment=PATH=%s:/usr/local/bin:/usr/bin:/bin\nExecStart=%s\nRestart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n", a.appDir(), a.configFile(), a.dataDir(), filepath.Join(a.appDir(), "ui"), filepath.Join(a.root(), "workspace"), a.binDir(), a.binaryPath())
	if err := os.MkdirAll(a.unitDir(), 0o700); err != nil {
		return err
	}
	return writeAtomic(a.unitPath(), []byte(unit), 0o600)
}

func (a *App) downloadRelease(ctx context.Context, requestedTag string) (string, releaseInfo, error) {
	var zero releaseInfo
	apiURL := a.opts.APIURL
	if requestedTag != "" {
		apiURL = strings.TrimRight(apiURL, "/") + "/tags/" + requestedTag
		if strings.HasSuffix(a.opts.APIURL, "/latest") {
			apiURL = strings.TrimSuffix(a.opts.APIURL, "/latest") + "/tags/" + requestedTag
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", zero, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := a.opts.HTTPClient.Do(request)
	if err != nil {
		return "", zero, fmt.Errorf("fetch release: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", zero, fmt.Errorf("fetch release: HTTP %d", response.StatusCode)
	}
	var rel release
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&rel); err != nil {
		return "", zero, fmt.Errorf("decode release metadata: %w", err)
	}
	if rel.Draft || !validTag(rel.TagName) || (requestedTag == "" && rel.Prerelease) || (requestedTag != "" && rel.TagName != requestedTag) {
		return "", zero, errors.New("GitHub returned an invalid, draft, or unexpected release")
	}
	version := strings.TrimPrefix(rel.TagName, "v")
	assetName := fmt.Sprintf("toolsmith_%s_%s_%s.tar.gz", version, a.opts.GOOS, a.opts.GOARCH)
	assetURL, sumsURL := "", ""
	for _, asset := range rel.Assets {
		switch asset.Name {
		case assetName:
			assetURL = asset.URL
		case "SHA256SUMS":
			sumsURL = asset.URL
		}
	}
	if assetURL == "" || sumsURL == "" {
		return "", zero, fmt.Errorf("release %s is missing %s or SHA256SUMS", rel.TagName, assetName)
	}
	stage, err := os.MkdirTemp("", "toolsmith-release-*")
	if err != nil {
		return "", zero, err
	}
	cleanup := func(e error) (string, releaseInfo, error) { os.RemoveAll(stage); return "", zero, e }
	archivePath := filepath.Join(stage, assetName)
	if err := a.download(ctx, assetURL, archivePath, 512<<20); err != nil {
		return cleanup(err)
	}
	sumsPath := filepath.Join(stage, "SHA256SUMS")
	if err := a.download(ctx, sumsURL, sumsPath, 1<<20); err != nil {
		return cleanup(err)
	}
	if err := verifySHA256SUMS(sumsPath, archivePath, assetName); err != nil {
		return cleanup(err)
	}
	payload := filepath.Join(stage, "payload")
	if err := os.Mkdir(payload, 0o700); err != nil {
		return cleanup(err)
	}
	if err := extractArchive(archivePath, payload); err != nil {
		return cleanup(err)
	}
	var info releaseInfo
	metadata, err := os.ReadFile(filepath.Join(payload, "release.json"))
	if err != nil {
		return cleanup(fmt.Errorf("release metadata missing: %w", err))
	}
	if err := json.Unmarshal(metadata, &info); err != nil {
		return cleanup(fmt.Errorf("invalid release metadata: %w", err))
	}
	if info.Version != version || info.Ref != rel.TagName || strings.TrimSpace(info.Commit) == "" {
		return cleanup(errors.New("release.json does not match GitHub release tag or has no commit"))
	}
	if st, err := os.Stat(filepath.Join(payload, a.binaryFileName())); err != nil || !st.Mode().IsRegular() {
		return cleanup(errors.New("release archive does not contain the toolsmith binary"))
	}
	if st, err := os.Stat(filepath.Join(payload, "ui")); err != nil || !st.IsDir() {
		return cleanup(errors.New("release archive does not contain the UI directory"))
	}
	return payload, info, nil
}

func (a *App) releaseAssetHTTPClient() *http.Client {
	client := *a.opts.HTTPClient
	client.Timeout = releaseDownloadTimeout
	return &client
}

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func (a *App) download(ctx context.Context, url, destination string, limit int64) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := a.releaseAssetHTTPClient().Do(request)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || isTimeoutError(err) {
			return fmt.Errorf("download release asset timed out (limit %s); check the network and retry: %w", releaseDownloadTimeout, err)
		}
		return fmt.Errorf("download release asset: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download release asset: HTTP %d", response.StatusCode)
	}
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, io.LimitReader(response.Body, limit+1))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	st, err := os.Stat(destination)
	if err != nil {
		return err
	}
	if st.Size() > limit {
		return errors.New("release asset exceeds size limit")
	}
	return nil
}

func (a *App) installStage(stage string, info releaseInfo, keepPrevious bool) error {
	if err := a.ensureDirectories(); err != nil {
		return err
	}
	newBinary := filepath.Join(stage, a.binaryFileName())
	if err := os.Chmod(newBinary, 0o755); err != nil {
		return err
	}
	currentBinary, currentErr := a.existingBinaryPath()
	if currentErr != nil && !errors.Is(currentErr, os.ErrNotExist) {
		return currentErr
	}
	if keepPrevious {
		if _, err := os.Stat(filepath.Join(a.appDir(), "release.json")); err == nil {
			if err := copyFileAtomic(filepath.Join(a.appDir(), "release.json.previous"), filepath.Join(a.appDir(), "release.json"), 0o600); err != nil {
				return fmt.Errorf("preserve previous release metadata: %w", err)
			}
		}
		if currentErr == nil {
			if err := copyFileAtomic(a.binaryPath()+".previous", currentBinary, 0o755); err != nil {
				return fmt.Errorf("preserve previous binary: %w", err)
			}
		}
		oldUI := filepath.Join(a.appDir(), "ui")
		if _, err := os.Stat(oldUI); err == nil {
			if err := os.RemoveAll(oldUI + ".previous"); err != nil {
				return err
			}
			if err := os.Rename(oldUI, oldUI+".previous"); err != nil {
				return err
			}
		}
	}
	if err := copyFileAtomic(a.binaryPath(), newBinary, 0o755); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	// The current binary and its rollback copy now live under the canonical
	// name. Remove legacy paths only after both copies have succeeded.
	if a.legacyBinaryPath() != a.binaryPath() {
		_ = os.Remove(a.legacyBinaryPath())
		_ = os.Remove(a.legacyBinaryPath() + ".previous")
	}
	bunName := "bun"
	if a.opts.GOOS == "windows" {
		bunName = "bun.exe"
	}
	bunSource := filepath.Join(stage, bunName)
	if _, err := os.Stat(bunSource); err == nil {
		if err := copyFileAtomic(filepath.Join(a.binDir(), bunName), bunSource, 0o755); err != nil {
			return fmt.Errorf("install bundled Bun runtime: %w", err)
		}
	} else if a.opts.GOOS == "android" {
		if err := ensureTermuxBun(); err != nil {
			return err
		}
	}
	for _, tool := range []string{"ast-grep", "gh"} {
		name := tool
		if a.opts.GOOS == "windows" {
			name += ".exe"
		}
		source := filepath.Join(stage, name)
		if _, err := os.Stat(source); err == nil {
			if err := copyFileAtomic(filepath.Join(a.binDir(), name), source, 0o755); err != nil {
				return fmt.Errorf("install bundled %s: %w", tool, err)
			}
			if a.opts.GOOS != "windows" {
				link := filepath.Join(a.userBinDir(), name)
				_ = os.Remove(link)
				if err := os.Symlink(filepath.Join(a.binDir(), name), link); err != nil {
					return fmt.Errorf("expose %s on PATH: %w", tool, err)
				}
			}
		} else if a.opts.GOOS == "android" && tool == "gh" {
			if err := ensureTermuxPackage("gh"); err != nil {
				return err
			}
		}
	}
	if a.opts.GOOS == "android" {
		if _, err := os.Stat(filepath.Join(a.binDir(), "ast-grep")); errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(a.opts.Stdout, "Optional tools: ast_grep and ast_edit are unavailable on Termux (ast-grep is not published in the official Termux repository).")
		}
	}
	uiStage := filepath.Join(stage, "ui")
	uiTarget := filepath.Join(a.appDir(), "ui")
	if err := replaceDirectory(uiTarget, uiStage); err != nil {
		return fmt.Errorf("install UI: %w", err)
	}
	if err := copyFileAtomic(filepath.Join(a.appDir(), "release.json"), filepath.Join(stage, "release.json"), 0o600); err != nil {
		return err
	}
	archDir := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[a.opts.GOARCH]
	if archDir != "" {
		vendorDir := filepath.Join(stage, "vendor-ydotool", archDir)
		for _, name := range []string{"ydotool", "ydotoold"} {
			source := filepath.Join(vendorDir, name)
			if _, err := os.Stat(source); err == nil {
				if err := copyFileAtomic(filepath.Join(a.binDir(), name), source, 0o755); err != nil {
					return fmt.Errorf("install bundled %s: %w", name, err)
				}
			}
		}
	}
	if a.opts.GOOS == "windows" {
		launcher := "@echo off\r\n\"%~dp0toolsmith.exe\" %*\r\n"
		return writeAtomic(filepath.Join(a.binDir(), "toolsmith.cmd"), []byte(launcher), 0o600)
	}
	// The installed executable itself is named toolsmith. Expose it directly
	// through the user's PATH; a wrapper in bin/ would overwrite the binary.
	link := filepath.Join(a.userBinDir(), "toolsmith")
	_ = os.Remove(link)
	if err := os.Symlink(a.binaryPath(), link); err != nil {
		return err
	}
	if a.isTermux() {
		if err := a.configureTermuxLauncher(); err != nil {
			return fmt.Errorf("expose toolsmith on Termux PATH: %w", err)
		}
	}
	return nil
}

// Termux already puts $PREFIX/bin on PATH. Expose the stable launcher there
// rather than relying on ~/.toolsmith/bin being added to each shell's PATH.
func (a *App) configureTermuxLauncher() error {
	if !a.isTermux() {
		return nil
	}
	dir := filepath.Join(a.opts.Prefix, "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	link := filepath.Join(dir, "toolsmith")
	target := filepath.Join(a.binDir(), "toolsmith")
	if existing, err := os.Readlink(link); err == nil {
		if existing == target {
			return nil
		}
		return fmt.Errorf("%s already links to %s", link, existing)
	} else if err == nil {
		return fmt.Errorf("%s already exists and is not a symlink", link)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(link); err == nil {
		return fmt.Errorf("%s already exists and will not be overwritten", link)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Symlink(target, link)
}

func (a *App) removeTermuxLauncher() error {
	if !a.isTermux() {
		return nil
	}
	link := filepath.Join(a.opts.Prefix, "bin", "toolsmith")
	target, err := os.Readlink(link)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if target != filepath.Join(a.binDir(), "toolsmith") {
		return fmt.Errorf("refusing to remove unrelated Termux command symlink %s", link)
	}
	return os.Remove(link)
}

func (a *App) configureTermuxService() error {
	if !a.isTermux() {
		return nil
	}
	fail := func(err error) error {
		fmt.Fprintf(a.opts.Stderr, "SERVICE VERIFICATION: FAILED — %v\n", err)
		fmt.Fprintf(a.opts.Stderr, "Recovery: ensure termux-services is installed; if runsvdir is not running, run `service-daemon start`, then `sv-enable toolsmith` and `sv status toolsmith`. Binary remains at %q.\n", a.binaryPath())
		return fmt.Errorf("Termux service verification failed: %w", err)
	}
	serviceDir := a.termuxServiceDir()
	if err := os.MkdirAll(serviceDir, 0o700); err != nil {
		return fail(fmt.Errorf("create service directory: %w", err))
	}
	if err := os.MkdirAll(filepath.Join(serviceDir, "log"), 0o700); err != nil {
		return fail(fmt.Errorf("create service log directory: %w", err))
	}
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
	shebang := "#!" + filepath.Join(a.opts.Prefix, "bin", "sh") + "\n"
	run := shebang + "cd " + quote(a.appDir()) + "\nexport NODE_ENV=production\nexport TOOLSMITH_CONFIG=" + quote(a.configFile()) + "\nexport TOOLSMITH_DATA_DIR=" + quote(a.dataDir()) + "\nexport TOOLSMITH_UI_DIR=" + quote(filepath.Join(a.appDir(), "ui")) + "\nexport TOOLSMITH_DEFAULT_CWD=" + quote(filepath.Join(a.root(), "workspace")) + "\nexport PATH=" + quote(a.binDir()+":"+os.Getenv("PATH")) + "\nexec " + quote(a.binaryPath()) + "\n"
	logRun := shebang + "exec " + quote(filepath.Join(a.opts.Prefix, "share", "termux-services", "svlogger")) + "\n"
	if err := writeAtomic(filepath.Join(serviceDir, "run"), []byte(run), 0o700); err != nil {
		return fail(fmt.Errorf("write service run script: %w", err))
	}
	if err := writeAtomic(filepath.Join(serviceDir, "log", "run"), []byte(logRun), 0o700); err != nil {
		return fail(fmt.Errorf("write service log script: %w", err))
	}
	if !a.termuxServiceAvailable() {
		if pkg, err := exec.LookPath("pkg"); err == nil {
			cmd := exec.Command(pkg, "install", "-y", "termux-services", "runit")
			cmd.Stdout, cmd.Stderr = a.opts.Stdout, a.opts.Stderr
			if installErr := cmd.Run(); installErr != nil {
				return fail(fmt.Errorf("could not install termux-services and runit: %w; retry `pkg install -y termux-services runit`", installErr))
			}
		}
	}
	if !a.termuxServiceAvailable() {
		return fail(fmt.Errorf("termux-services is unavailable; install with `pkg install -y termux-services runit`"))
	}

	// termux-services installs login hooks, but they do not run in the shell
	// that performed pkg install. Start its official daemon and wait until
	// runsv has created the service's supervise/ok FIFO before calling sv.
	svDir := filepath.Join(a.opts.Prefix, "var", "service")
	if err := os.MkdirAll(svDir, 0o700); err != nil {
		return fail(fmt.Errorf("create supervisor directory: %w", err))
	}
	supervisorReady := filepath.Join(serviceDir, "supervise", "ok")
	// The shell login hook may already have started runsvdir. Avoid invoking
	// service-daemon twice: its start-stop-daemon wrapper is not idempotent.
	if err := waitForTermuxSupervisor(supervisorReady, 250*time.Millisecond); err != nil && !termuxServiceDaemonRunning(a.opts.Prefix) {
		if startErr := a.runTermuxCommand("service-daemon", "start"); startErr != nil {
			return fail(fmt.Errorf("could not start runsvdir: %w", startErr))
		}
	}
	if err := waitForTermuxSupervisor(supervisorReady, 5*time.Second); err != nil {
		return fail(fmt.Errorf("runsvdir did not prepare Toolsmith supervision: %w", err))
	}
	if err := a.runTermuxCommand("sv-enable", "toolsmith"); err != nil {
		return fail(fmt.Errorf("enable Toolsmith service: %w", err))
	}
	if err := a.termuxServiceCommand("start"); err != nil {
		return fail(fmt.Errorf("start Toolsmith service: %w", err))
	}
	status, err := a.termuxServiceStatus()
	if status != "" {
		fmt.Fprintf(a.opts.Stdout, "Termux service status: %s\n", status)
	} else {
		fmt.Fprintln(a.opts.Stdout, "Termux service status: no status output")
	}
	if err != nil {
		return fail(fmt.Errorf("`sv status toolsmith` failed: %w", err))
	}
	if !strings.Contains(status, "run:") || strings.Contains(status, "down:") {
		return fail(fmt.Errorf("`sv status toolsmith` did not report a running service: %s", status))
	}
	fmt.Fprintln(a.opts.Stdout, "SERVICE VERIFICATION: RUNNING")
	return nil
}

func termuxServiceDaemonRunning(prefix string) bool {
	data, err := os.ReadFile(filepath.Join(prefix, "var", "run", "service-daemon.pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return false
	}
	return processAlive(pid)
}

func waitForTermuxSupervisor(readyPath string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if info, err := os.Stat(readyPath); err == nil && info.Mode()&os.ModeNamedPipe != 0 {
			return nil
		} else if err == nil {
			return fmt.Errorf("%s exists but is not a runit FIFO", readyPath)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s was not created within %s", readyPath, timeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (a *App) runTermuxCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), "PREFIX="+a.opts.Prefix, "SVDIR="+filepath.Join(a.opts.Prefix, "var", "service"), "LOGDIR="+filepath.Join(a.opts.Prefix, "var", "log"))
	cmd.Stdout, cmd.Stderr, cmd.Stdin = a.opts.Stdout, a.opts.Stderr, os.Stdin
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

func (a *App) termuxServiceStatus() (string, error) {
	if !a.termuxServiceAvailable() {
		return "", errors.New("termux-services is unavailable")
	}
	cmd := exec.Command("sv", "status", "toolsmith")
	cmd.Env = append(os.Environ(), "PREFIX="+a.opts.Prefix, "SVDIR="+filepath.Join(a.opts.Prefix, "var", "service"), "LOGDIR="+filepath.Join(a.opts.Prefix, "var", "log"))
	var output strings.Builder
	cmd.Stdout = &output
	cmd.Stderr = a.opts.Stderr
	if err := cmd.Run(); err != nil {
		return strings.TrimSpace(output.String()), fmt.Errorf("sv status toolsmith: %w", err)
	}
	return strings.TrimSpace(output.String()), nil
}

func (a *App) termuxServiceCommand(command string) error {
	if !a.termuxServiceAvailable() {
		return fmt.Errorf("termux-services is unavailable; install it with `pkg install termux-services`, then run `service-daemon start && sv-enable toolsmith`; manual fallback: %q", a.binaryPath())
	}
	if command == "logs" {
		return a.runCommand("tail", "-n", "100", "-F", filepath.Join(a.termuxLogDir(), "current"))
	}
	verb := map[string]string{"start": "up", "stop": "down", "restart": "restart", "status": "status"}[command]
	if verb == "" {
		return fmt.Errorf("unsupported Termux service command %q", command)
	}
	return a.runTermuxCommand("sv", verb, "toolsmith")
}

func ensureTermuxBun() error {
	if _, err := exec.LookPath("bun"); err == nil {
		return nil
	}
	pkg, err := exec.LookPath("pkg")
	if err != nil {
		return errors.New("Bun is missing and the Termux pkg command is unavailable")
	}
	command := exec.Command(pkg, "install", "-y", "bun")
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("install Bun from Termux packages: %w", err)
	}
	if _, err := exec.LookPath("bun"); err != nil {
		return errors.New("Termux Bun package installed but bun is not available on PATH")
	}
	return nil
}

func ensureTermuxPackage(name string) error {
	if _, err := exec.LookPath(name); err == nil {
		return nil
	}
	pkg, err := exec.LookPath("pkg")
	if err != nil {
		return fmt.Errorf("%s is missing and the Termux pkg command is unavailable", name)
	}
	command := exec.Command(pkg, "install", "-y", name)
	output, runErr := command.CombinedOutput()
	if runErr != nil {
		return fmt.Errorf("install %s from Termux packages: %w: %s", name, runErr, strings.TrimSpace(string(output)))
	}
	if _, err := exec.LookPath(name); err != nil {
		return fmt.Errorf("Termux package %s installed but binary is not available on PATH", name)
	}
	return nil
}

func (a *App) rollback() error {
	current, err := a.existingBinaryPath()
	if err != nil {
		return errors.New("Toolsmith is not installed; run: toolsmith install")
	}
	previous := a.binaryPath() + ".previous"
	if _, err := os.Stat(previous); errors.Is(err, os.ErrNotExist) {
		// A legacy installation may have a rollback copy beside toolsmith-go.
		legacyPrevious := a.legacyBinaryPath() + ".previous"
		if _, legacyErr := os.Stat(legacyPrevious); legacyErr == nil {
			previous = legacyPrevious
		} else {
			return errors.New("no previous binary is available for rollback")
		}
	} else if err != nil {
		return err
	}
	if a.isTermux() {
		if err := a.termuxServiceCommand("stop"); err != nil {
			return err
		}
	} else if a.opts.GOOS == "linux" {
		if err := a.systemctl("stop", serviceName); err != nil {
			return err
		}
	}
	if current != a.binaryPath() {
		// Migrate the running legacy executable into the canonical location
		// before rollback so both current and legacy .previous files work.
		if err := os.Rename(current, a.binaryPath()); err != nil {
			return err
		}
	}
	if err := os.Rename(a.binaryPath(), a.binaryPath()+".failed"); err != nil {
		return err
	}
	if err := os.Rename(previous, a.binaryPath()); err != nil {
		_ = os.Rename(a.binaryPath()+".failed", a.binaryPath())
		return err
	}
	oldUI := filepath.Join(a.appDir(), "ui.previous")
	if _, err := os.Stat(oldUI); err == nil {
		failedUI := filepath.Join(a.appDir(), "ui.failed")
		_ = os.RemoveAll(failedUI)
		_ = os.Rename(filepath.Join(a.appDir(), "ui"), failedUI)
		if err := os.Rename(oldUI, filepath.Join(a.appDir(), "ui")); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(a.appDir(), "release.json.previous")); err == nil {
		if err := os.Rename(filepath.Join(a.appDir(), "release.json.previous"), filepath.Join(a.appDir(), "release.json")); err != nil {
			return err
		}
	}
	_ = os.Remove(a.binaryPath() + ".failed")
	_ = os.Remove(a.legacyBinaryPath())
	_ = os.Remove(a.legacyBinaryPath() + ".previous")
	_ = os.RemoveAll(filepath.Join(a.appDir(), "ui.failed"))
	if a.isTermux() {
		if err := a.configureTermuxService(); err != nil {
			return err
		}
		if err := a.termuxServiceCommand("start"); err != nil {
			return err
		}
	} else if a.opts.GOOS == "linux" {
		if err := a.writeUnit(); err != nil {
			return err
		}
		if err := a.systemctl("daemon-reload"); err != nil {
			return err
		}
		if err := a.systemctl("start", serviceName); err != nil {
			return err
		}
	}
	fmt.Fprintln(a.opts.Stdout, "Rolled back to the previous Toolsmith binary and UI.")
	return nil
}

func (a *App) uninstall(purge bool) error {
	if a.isTermux() {
		if _, err := exec.LookPath("sv"); err == nil {
			_ = a.runTermuxCommand("sv", "down", "toolsmith")
		}
		if _, err := exec.LookPath("sv-disable"); err == nil {
			_ = a.runTermuxCommand("sv-disable", "toolsmith")
		}
		_ = os.RemoveAll(a.termuxServiceDir())
		_ = os.RemoveAll(a.termuxLogDir())
	} else if a.opts.GOOS == "linux" {
		_ = a.systemctl("disable", "--now", serviceName)
		_ = os.Remove(a.unitPath())
		_ = a.systemctl("daemon-reload")
	}
	if a.opts.GOOS == "windows" {
		_ = os.Remove(filepath.Join(a.binDir(), "toolsmith.cmd"))
	} else {
		_ = os.Remove(filepath.Join(a.userBinDir(), "toolsmith"))
	}
	if err := a.removeTermuxLauncher(); err != nil {
		return err
	}
	if purge {
		if err := os.RemoveAll(a.root()); err != nil {
			return err
		}
		fmt.Fprintln(a.opts.Stdout, "Uninstalled Toolsmith and removed its data.")
		return nil
	}
	// Remove both historical executable names even when the user keeps config/data.
	_ = os.Remove(a.binaryPath())
	_ = os.Remove(a.binaryPath() + ".previous")
	_ = os.Remove(a.legacyBinaryPath())
	_ = os.Remove(a.legacyBinaryPath() + ".previous")
	for _, path := range []string{a.appDir(), a.binDir()} {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	fmt.Fprintf(a.opts.Stdout, "Uninstalled Toolsmith. Config and data were preserved in %s.\n", a.root())
	return nil
}

func (a *App) readInstalledRelease() (releaseInfo, error) {
	var info releaseInfo
	data, err := os.ReadFile(filepath.Join(a.appDir(), "release.json"))
	if err != nil {
		return info, err
	}
	err = json.Unmarshal(data, &info)
	return info, err
}
func (a *App) systemctl(args ...string) error {
	return a.runCommand(a.opts.Systemctl, append([]string{"--user"}, args...)...)
}
func (a *App) runCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = a.opts.Stdout
	cmd.Stderr = a.opts.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}
func (a *App) runCommandQuiet(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

func normalizeReleaseTag(version string) (string, error) {
	version = strings.TrimSpace(version)
	if strings.HasPrefix(version, "v") {
		version = strings.TrimPrefix(version, "v")
	}
	if !validVersion(version) {
		return "", fmt.Errorf("invalid version %q: expected MAJOR.MINOR.PATCH with an optional prerelease suffix", version)
	}
	return "v" + version, nil
}

func validTag(tag string) bool {
	if !strings.HasPrefix(tag, "v") {
		return false
	}
	return validVersion(strings.TrimPrefix(tag, "v"))
}

func validVersion(version string) bool {
	core := version
	if i := strings.IndexByte(core, '-'); i >= 0 {
		pre := core[i+1:]
		core = core[:i]
		if pre == "" {
			return false
		}
		for _, identifier := range strings.Split(pre, ".") {
			if identifier == "" {
				return false
			}
			for _, r := range identifier {
				if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-') {
					return false
				}
			}
		}
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func verifySHA256SUMS(manifestPath, archivePath, assetName string) error {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	found := ""
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == assetName {
			if found != "" {
				return errors.New("SHA256SUMS contains duplicate entries for release asset")
			}
			found = fields[0]
		}
	}
	if len(found) != sha256.Size*2 {
		return fmt.Errorf("SHA256SUMS does not contain a valid SHA-256 entry for %s", assetName)
	}
	if _, err := hex.DecodeString(found); err != nil {
		return errors.New("SHA256SUMS contains an invalid digest")
	}
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != strings.ToLower(found) {
		return fmt.Errorf("SHA-256 mismatch for %s: expected %s, got %s", assetName, found, actual)
	}
	return nil
}

func extractArchive(archivePath, destination string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	root, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	entries := 0
	var expanded int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		entries++
		if entries > 10000 {
			return errors.New("release archive contains too many entries")
		}
		if header.Size < 0 || header.Size > 256<<20 {
			return fmt.Errorf("release archive entry %q exceeds size limit", header.Name)
		}
		expanded += header.Size
		if expanded > 1<<30 {
			return errors.New("release archive exceeds expanded size limit")
		}
		name := filepath.Clean(filepath.FromSlash(header.Name))
		if name == "." {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe archive path %q", header.Name)
		}
		target := filepath.Join(root, name)
		if target != root && !strings.HasPrefix(target, root+string(filepath.Separator)) {
			return fmt.Errorf("unsafe archive path %q", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(header.Mode) & 0o755
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, io.LimitReader(reader, 256<<20))
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return fmt.Errorf("unsupported archive entry type for %q", header.Name)
		}
	}
	return nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".toolsmith-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
func copyFileAtomic(destination, source string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".toolsmith-copy-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, input); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := os.Remove(destination); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.Rename(name, destination)
}
func replaceDirectory(destination, source string) error {
	stage := destination + ".new"
	_ = os.RemoveAll(stage)
	if err := copyTree(source, stage); err != nil {
		return err
	}
	old := destination + ".swap"
	_ = os.RemoveAll(old)
	if _, err := os.Stat(destination); err == nil {
		if err := os.Rename(destination, old); err != nil {
			return err
		}
	}
	if err := os.Rename(stage, destination); err != nil {
		_ = os.Rename(old, destination)
		return err
	}
	return os.RemoveAll(old)
}
func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("symlinks are not allowed in release UI")
		}
		return copyFileAtomic(target, path, 0o644)
	})
}
