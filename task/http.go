package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"
)

const maxRequestBytes = 64 << 10

type taskResponse struct {
	ID     int     `json:"id"`
	Status Status  `json:"status"`
	Result *Result `json:"result,omitempty"`
}

// NewHTTPHandler exposes the pool and its task store over HTTP.
func NewHTTPHandler(pool *Pool, submitTimeout time.Duration) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tasks", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Text string `json:"text"`
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body exceeds 64 KiB")
				return
			}
			writeError(w, http.StatusBadRequest, "could not read request body")
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if !utf8.Valid(body) || decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
			writeError(w, http.StatusBadRequest, "expected one JSON object with a text field")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), submitTimeout)
		defer cancel()
		created, err := pool.CreateAndSubmit(ctx, request.Text)
		switch {
		case errors.Is(err, ErrInvalidInput):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, ErrPoolClosed):
			writeError(w, http.StatusServiceUnavailable, "worker pool is shutting down")
		case errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusServiceUnavailable, "queue slot was not available before the submission deadline")
		case errors.Is(err, context.Canceled):
			writeError(w, http.StatusRequestTimeout, "submission canceled")
		case err != nil:
			writeError(w, http.StatusInternalServerError, "could not submit task")
		default:
			w.Header().Set("Location", "/tasks/"+strconv.Itoa(created.ID))
			writeJSON(w, http.StatusAccepted, taskResponse{ID: created.ID, Status: created.Status})
		}
	})

	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id < 1 {
			writeError(w, http.StatusBadRequest, "task ID must be a positive integer")
			return
		}
		current, err := pool.service.Get(id)
		if err != nil {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		response := taskResponse{ID: id, Status: current.Status}
		if current.Status == Completed {
			response.Result = &current.Result
		}
		writeJSON(w, http.StatusOK, response)
	})
	return mux
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
