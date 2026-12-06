package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sis-text-analyzer/task"
)

func TestShutdownStopsHTTPAndCompletesAcceptedWork(t *testing.T) {
	service := task.NewService()
	pool, err := task.NewPool(service, 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Shutdown()
	server := httptest.NewServer(task.NewHTTPHandler(pool, time.Second))
	defer server.Close()

	client := server.Client()
	client.Timeout = 2 * time.Second
	response, err := client.Post(server.URL+"/tasks", "application/json", strings.NewReader(`{"text":"Go 2026"}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusAccepted || response.Header.Get("Location") != "/tasks/1" {
		t.Fatalf("POST response = %d %v", response.StatusCode, response.Header)
	}
	if err := shutdown(server.Config, pool, time.Second); err != nil {
		t.Fatal(err)
	}
	saved, err := service.Get(1)
	if err != nil || saved.Status != task.Completed || saved.Result.Digits != 4 {
		t.Fatalf("task after shutdown = %+v, %v", saved, err)
	}
	if _, err := pool.CreateAndSubmit(context.Background(), "after shutdown"); err != task.ErrPoolClosed {
		t.Fatalf("submit after shutdown: %v", err)
	}
	response, err = client.Get(server.URL + "/tasks/1")
	if err == nil {
		response.Body.Close()
		t.Fatal("HTTP server still accepts requests after shutdown")
	}
}
