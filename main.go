package main

import (
	"context"
	_ "embed"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"welldone/internal/auth"
	"welldone/internal/server"
	"welldone/internal/sse"
	"welldone/internal/store"
)

//go:embed welldone_llc_private_wealth_beteiligungsportal.html
var indexHTML []byte

func main() {
	dataDir := envOr("DATA_DIR", "/data")
	initialPin := os.Getenv("ADMIN_PIN")
	if initialPin == "" {
		initialPin = os.Getenv("INITIAL_PASSWORD")
	}
	envSecret := os.Getenv("SESSION_SECRET")

	basicPass := strings.TrimSpace(os.Getenv("BASIC_AUTH_PASSWORD"))
	if basicPass == "" {
		basicPass = strings.TrimSpace(os.Getenv("VIEWER_PASSWORD"))
	}
	if basicPass == "" {
		basicPass = strings.TrimSpace(initialPin)
	}
	if basicPass == "" {
		basicPass = "welldone2026"
	}
	basicAuth := server.BasicAuthConfig{
		Enabled:  !strings.EqualFold(strings.TrimSpace(os.Getenv("DISABLE_BASIC_AUTH")), "true"),
		Username: envOr("BASIC_AUTH_USER", "welldone"),
		Password: basicPass,
	}
	fxWebhookSecret := strings.TrimSpace(os.Getenv("FX_WEBHOOK_SECRET"))

	st, sessionSecret, err := store.Open(dataDir, initialPin, envSecret)
	if err != nil {
		log.Fatalf("failed to open store in %s: %v", dataDir, err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Printf("error closing store: %v", err)
		}
	}()
	if basicAuth.Enabled {
		if err := st.SeedBasicAuth(basicAuth.Username, basicAuth.Password); err != nil {
			log.Fatalf("failed to initialize basic auth: %v", err)
		}
	}

	authMgr := auth.NewManager(sessionSecret)
	hub := sse.NewHub()
	srvHandler := server.New(st, authMgr, hub, basicAuth, fxWebhookSecret, indexHTML)

	httpSrv := &http.Server{
		Handler:           srvHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, socketPath, err := openListener()
	if err != nil {
		log.Fatalf("failed to open listener: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case <-sigCtx.Done():
		log.Println("shutdown signal received")
	case err := <-errCh:
		if err != nil {
			log.Printf("server error: %v", err)
		}
	}

	hub.CloseAll()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(ctx); err != nil {
		log.Printf("http shutdown error: %v", err)
	}
	if socketPath != "" {
		_ = os.Remove(socketPath)
	}
}

func openListener() (net.Listener, string, error) {
	if sock := strings.TrimSpace(os.Getenv("UNIX")); sock != "" {
		if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
			return nil, "", err
		}
		_ = os.Remove(sock)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return nil, "", err
		}
		if err := os.Chmod(sock, 0o666); err != nil {
			_ = ln.Close()
			_ = os.Remove(sock)
			return nil, "", err
		}
		log.Printf("listening on unix socket %s", sock)
		return ln, sock, nil
	}

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	if !strings.HasPrefix(port, ":") && !strings.Contains(port, ":") {
		port = ":" + port
	}
	ln, err := net.Listen("tcp", port)
	if err != nil {
		return nil, "", err
	}
	log.Printf("listening on %s", ln.Addr().String())
	return ln, "", nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
