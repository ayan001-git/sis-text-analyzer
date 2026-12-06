package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func request(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func decodeTask(w *httptest.ResponseRecorder) (taskResponse, error) {
	var result taskResponse
	err := json.Unmarshal(w.Body.Bytes(), &result)
	return result, err
}

func TestHTTPValidation(t *testing.T) {
	pool, err := NewPool(NewService(), 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Shutdown()
	handler := NewHTTPHandler(pool, time.Second)

	for _, tc := range []struct {
		name, method, path, body string
		code                     int
	}{
		{"malformed", "POST", "/tasks", `{"text":`, 400},
		{"trailing JSON", "POST", "/tasks", `{"text":"Go"} {}`, 400},
		{"unknown field", "POST", "/tasks", `{"txt":"Go"}`, 400},
		{"blank", "POST", "/tasks", `{"text":"  "}`, 400},
		{"invalid UTF-8", "POST", "/tasks", "{\"text\":\"\xff\"}", 400},
		{"oversized", "POST", "/tasks", strings.Repeat(" ", maxRequestBytes+1), 413},
		{"invalid ID", "GET", "/tasks/no", "", 400},
		{"unknown ID", "GET", "/tasks/100", "", 404},
		{"wrong method", "PUT", "/tasks", "", 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := request(handler, tc.method, tc.path, tc.body)
			if response.Code != tc.code {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.code, response.Body)
			}
			if tc.code != 405 {
				var body map[string]string
				if response.Header().Get("Content-Type") != "application/json" ||
					json.Unmarshal(response.Body.Bytes(), &body) != nil || body["error"] == "" {
					t.Fatalf("expected a JSON error, got %s", response.Body)
				}
			}
		})
	}
}

func TestHTTPAsyncQueueTimeoutCancellationAndShutdown(t *testing.T) {
	s := NewService()
	started := make(chan string, 3)
	release := make(chan struct{})
	s.analyzer = analyzerFunc(func(text string) Result {
		started <- text
		<-release
		return TextAnalyzer{}.Analyze(text)
	})
	pool, err := NewPool(s, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer pool.Shutdown()
	defer unblock()

	handler := NewHTTPHandler(pool, time.Second)
	for i := 1; i <= 3; i++ {
		r := httptest.NewRequest("POST", "/tasks", strings.NewReader(`{"text":"Сәлем Go 2026"}`))
		ctx, cancel := context.WithCancel(r.Context())
		w := httptest.NewRecorder()
		returned := make(chan struct{})
		go func() {
			handler.ServeHTTP(w, r.WithContext(ctx))
			close(returned)
		}()
		receive(t, returned)
		cancel() // Once accepted, canceling the request cannot cancel the task.

		body, err := decodeTask(w)
		if w.Code != 202 || err != nil || body.ID != i || body.Status != Queued ||
			body.Result != nil || w.Header().Get("Location") != "/tasks/"+strconv.Itoa(i) ||
			w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("invalid POST response: %d %s %v", w.Code, w.Body, w.Header())
		}
		if i < 3 {
			if input := receive(t, started); input != "Сәлем Go 2026" {
				t.Fatalf("unexpected input %q", input)
			}
		}
	}
	for id, want := range map[int]Status{1: Processing, 2: Processing, 3: Queued} {
		w := request(handler, "GET", "/tasks/"+strconv.Itoa(id), "")
		got, err := decodeTask(w)
		if w.Code != 200 || err != nil || got.ID != id || got.Status != want || got.Result != nil {
			t.Fatalf("invalid GET response: %d %s", w.Code, w.Body)
		}
	}

	// Both workers are blocked and the only queue slot is occupied.
	short := NewHTTPHandler(pool, 20*time.Millisecond)
	w := request(short, "POST", "/tasks", `{"text":"will time out"}`)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "submission deadline") {
		t.Fatalf("queue timeout = %d %s", w.Code, w.Body)
	}

	ctx, cancel := context.WithCancel(context.Background())
	waiting := &notifyingContext{Context: ctx, doneRead: make(chan struct{})}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/tasks", strings.NewReader(`{"text":"will cancel"}`))
	returned := make(chan struct{})
	go func() {
		// Observe that the pool is waiting before canceling the context.
		_, err := pool.CreateAndSubmit(waiting, "will cancel")
		if !errors.Is(err, context.Canceled) {
			t.Errorf("canceled submission returned %v", err)
		}
		close(returned)
	}()
	defer cancel()
	receive(t, waiting.doneRead)
	cancel()
	receive(t, returned)
	handler.ServeHTTP(w, r.WithContext(ctx))
	if w.Code != 408 || !strings.Contains(w.Body.String(), "canceled") {
		t.Fatalf("canceled HTTP submission = %d %s", w.Code, w.Body)
	}

	// A live submission waiting for space must wake as soon as shutdown begins.
	stopWait := &notifyingContext{Context: context.Background(), doneRead: make(chan struct{})}
	blocked := make(chan error, 1)
	go func() {
		_, err := pool.CreateAndSubmit(stopWait, "will be rejected")
		blocked <- err
	}()
	receive(t, stopWait.doneRead)

	shutdownContext, stopTimer := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stopTimer()
	if err := pool.ShutdownContext(shutdownContext); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown with blocked workers returned %v", err)
	}
	if err := receive(t, blocked); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("waiting submission returned %v", err)
	}
	w = request(handler, "POST", "/tasks", `{"text":"after shutdown"}`)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "shutting down") {
		t.Fatalf("submission after shutdown = %d %s", w.Code, w.Body)
	}

	unblock()
	shutdownContext, stopTimer = context.WithTimeout(context.Background(), time.Second)
	defer stopTimer()
	if err := pool.ShutdownContext(shutdownContext); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		w := request(handler, "GET", "/tasks/"+strconv.Itoa(i), "")
		got, err := decodeTask(w)
		want := Result{Words: 3, Characters: 13, Letters: 7, Digits: 4}
		if w.Code != 200 || err != nil || got.ID != i || got.Status != Completed ||
			got.Result == nil || *got.Result != want {
			t.Fatalf("completed GET response: %d %s", w.Code, w.Body)
		}
	}
	if len(s.tasks) != 3 || s.nextID != 4 {
		t.Fatal("a rejected submission consumed an ID or left a task")
	}
}

// Done signals that the submission reached the blocking select.
type notifyingContext struct {
	context.Context
	doneRead chan struct{}
	once     sync.Once
}

func (c *notifyingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.doneRead) })
	return c.Context.Done()
}

func TestHTTPConcurrentRequests(t *testing.T) {
	const total = 24
	pool, err := NewPool(NewService(), 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Shutdown()
	handler := NewHTTPHandler(pool, 3*time.Second)
	ids := make(chan int, total)
	start := make(chan struct{})
	for i := 0; i < total; i++ {
		go func() {
			<-start
			w := request(handler, "POST", "/tasks", fmt.Sprintf(`{"text":"task %d"}`, i))
			got, err := decodeTask(w)
			if w.Code != 202 || err != nil || got.Status != Queued {
				t.Errorf("invalid concurrent POST: %d %s", w.Code, w.Body)
				ids <- 0
				return
			}
			result := request(handler, "GET", w.Header().Get("Location"), "")
			current, err := decodeTask(result)
			if result.Code != 200 || err != nil || current.ID != got.ID {
				t.Errorf("invalid concurrent GET: %d %s", result.Code, result.Body)
			}
			ids <- got.ID
		}()
	}
	close(start)
	seen := make(map[int]bool)
	for i := 0; i < total; i++ {
		id := receive(t, ids)
		if id < 1 || id > total || seen[id] {
			t.Errorf("invalid or duplicate task ID %d", id)
		}
		seen[id] = true
	}
	pool.Shutdown()
	for id := range seen {
		got, err := pool.service.Get(id)
		if err != nil || got.Status != Completed || got.Result.Words != 2 || got.Result.Letters != 4 {
			t.Errorf("unexpected result for %d: %+v, %v", id, got, err)
		}
	}
}
