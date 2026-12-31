package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/database"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/events"
	"github.com/arosyihuddin/toolsmith-mcp/backend-go/internal/httpserver"
)

const defaultAddress = "127.0.0.1:48765"

func main() {
	address := os.Getenv("TOOLSMITH_ADDR")
	if address == "" {
		address = defaultAddress
	}

	dataDir := os.Getenv("TOOLSMITH_DATA_DIR")
	if dataDir == "" {
		switch os.Getenv("NODE_ENV") {
		case "development":
			dataDir = "./data"
		case "test":
			dataDir = "./.test-data"
		default:
			dataDir = "/var/lib/toolsmith"
		}
	}
	store, err := database.OpenDataDir(context.Background(), dataDir)
	if err != nil {
		log.Fatalf("SQLite initialization failed: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("SQLite close failed: %v", err)
		}
	}()

	bus := events.New()
	defer bus.Shutdown()
	app := httpserver.NewHandlerWithStore("dist/ui", store, bus)
	server := &http.Server{
		Addr:              address,
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)

	serverErrors := make(chan error, 1)
	go func() {
		log.Printf("Toolsmith Go server listening on %s", address)
		serverErrors <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErrors:
		app.Close()
		bus.Shutdown()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP server failed: %v", err)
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
}
