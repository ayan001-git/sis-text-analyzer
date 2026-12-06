package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sis-text-analyzer/task"
)

func main() {
	address := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *address); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context, address string) error {
	pool, err := task.NewPool(task.NewService(), 2, 3)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		pool.Shutdown()
		return err
	}

	server := &http.Server{
		Handler:           task.NewHTTPHandler(pool, 250*time.Millisecond),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	log.Printf("Text Analyzer listening on http://%s", listener.Addr())
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-served:
		served = nil
		serveErr = checkServeError(err)
	}

	shutdownErr := shutdown(server, pool, 10*time.Second)
	if served != nil {
		serveErr = checkServeError(<-served)
	}
	return errors.Join(serveErr, shutdownErr)
}

func checkServeError(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func shutdown(server *http.Server, pool *task.Pool, timeout time.Duration) error {
	pool.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var httpErr error
	if err := server.Shutdown(ctx); err != nil {
		httpErr = fmt.Errorf("HTTP shutdown: %w", err)
		_ = server.Close()
	}
	var poolErr error
	if err := pool.ShutdownContext(ctx); err != nil {
		poolErr = fmt.Errorf("worker pool shutdown: %w", err)
	}
	return errors.Join(httpErr, poolErr)
}
