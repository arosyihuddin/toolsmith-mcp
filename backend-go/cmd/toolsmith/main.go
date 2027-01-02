package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/cli"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/httpserver"
)

const defaultAddress = "127.0.0.1:48765"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && isCLICommand(args[0]) {
		if err := cli.New(cli.Options{}).Run(context.Background(), args); err != nil {
			log.Printf("[toolsmith] %v", err)
			os.Exit(1)
		}
		return
	}
	if err := runServer(); err != nil {
		log.Fatal(err)
	}
}

func isCLICommand(command string) bool {
	switch command {
	case "help", "--help", "-h", "version", "install", "update", "rollback", "start", "stop", "restart", "status", "logs", "token", "uninstall":
		return true
	default:
		return false
	}
}

func runServer() error {
	if configPath := os.Getenv("TOOLSMITH_CONFIG"); configPath != "" {
		if err := cli.ApplyConfig(configPath); err != nil {
			return err
		}
	} else if os.Getenv("NODE_ENV") == "production" {
		home, _ := os.UserHomeDir()
		if err := cli.ApplyConfig(home + "/.toolsmith/config/config.yml"); err != nil {
			return err
		}
	}
	address := os.Getenv("TOOLSMITH_ADDR")
	if address == "" {
		host := envOr("MCP_HTTP_HOST", "127.0.0.1")
		port, err := strconv.Atoi(envOr("MCP_HTTP_PORT", "48765"))
		if err != nil || port < 1 || port > 65535 {
			return errors.New("MCP_HTTP_PORT must be between 1 and 65535")
		}
		address = net.JoinHostPort(host, strconv.Itoa(port))
	}
	dataDir := os.Getenv("TOOLSMITH_DATA_DIR")
	if dataDir == "" {
		if os.Getenv("NODE_ENV") == "development" {
			dataDir = "./data"
		} else if os.Getenv("NODE_ENV") == "test" {
			dataDir = "./.test-data"
		} else {
			home, _ := os.UserHomeDir()
			dataDir = home + "/.toolsmith/data"
		}
	}
	uiDir := envOr("TOOLSMITH_UI_DIR", "dist/ui")
	store, err := database.OpenDataDir(context.Background(), dataDir)
	if err != nil {
		return err
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("SQLite close failed: %v", err)
		}
	}()
	bus := events.New()
	defer bus.Shutdown()
	app := httpserver.NewHandlerWithStore(uiDir, store, bus)
	server := &http.Server{Addr: address, Handler: app, ReadHeaderTimeout: 5 * time.Second}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	serverErrors := make(chan error, 1)
	go func() {
		log.Printf("%s", startupMessage(address))
		serverErrors <- server.ListenAndServe()
	}()
	select {
	case err := <-serverErrors:
		app.Close()
		bus.Shutdown()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-stop:
		bus.Shutdown()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			log.Printf("HTTP server shutdown failed: %v", err)
		}
		app.Close()
	}
	return nil
}
func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func startupMessage(address string) string {
	return "Toolsmith server listening on " + address
}
