package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	cfg, err := LoadConfig()
	if err != nil {
		log.Fatalf("[BRIDGE] config error: %v", err)
	}

	supa := NewSupabaseClient(cfg)
	manager := NewSessionManager(cfg, supa)
	manager.RestoreExistingSessions()

	srv := NewServer(cfg, manager)
	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("[BRIDGE] zen-wa-bridge listening on :%s (data_dir=%s)", cfg.Port, cfg.DataDir)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		log.Printf("[BRIDGE] received signal %s, shutting down...", sig)
	case err := <-errCh:
		log.Printf("[BRIDGE] server error: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	manager.Shutdown()
	log.Println("[BRIDGE] shutdown complete")
}
