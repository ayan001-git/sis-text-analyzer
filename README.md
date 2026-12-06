# Text Analyzer

SIS Checkpoint 3 · Golang Application Development

Text Analyzer accepts text as a task and counts whitespace-separated words, Unicode code points, letters, and digits. For example, `Hello Go world` yields 3 words, 14 characters, 12 letters, and 0 digits. Tasks and results are stored in memory by integer ID for the life of the process.

## Run

Use Go 1.27. From the directory containing `go.mod`:

```sh
go run ./cmd/server
```

The server listens on `http://127.0.0.1:8080`. You can set a different address with `go run ./cmd/server -addr 127.0.0.1:8081`. Leave the first terminal running and send requests from a second terminal.

To build the executable or run the original worker-pool demo:

```sh
go build -o text-analyzer.exe ./cmd/server
go run ./cmd/demo
```

On Windows, run the built executable with `.\text-analyzer.exe`. On Linux or macOS, run it with `./text-analyzer.exe`, or choose an output name without the extension.

## HTTP API

Send a task and retrieve it by the returned ID. The following commands work in Windows PowerShell:

```powershell
$task = Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8080/tasks -ContentType 'application/json' -Body '{"text":"Hello Go world"}'
$task
Invoke-RestMethod -Uri "http://127.0.0.1:8080/tasks/$($task.id)" | ConvertTo-Json
```

On Bash:

```sh
curl -i -H 'Content-Type: application/json' -d '{"text":"Hello Go world"}' http://127.0.0.1:8080/tasks
curl -i http://127.0.0.1:8080/tasks/1
```

### POST /tasks

Accepts a JSON object with a `text` field. Text must be valid UTF-8 and contain a non-whitespace character. The request body limit is 64 KiB. An accepted request returns `202 Accepted` with a `Location` header, for example `/tasks/1`.

```json
{"id":1,"status":"queued"}
```

The response captures the state at acceptance. The task may already have progressed by the time the client reads it.

### GET /tasks/{id}

Returns `200 OK` and a snapshot of the task. The `result` field is available after completion. If you receive `queued` or `processing`, retrieve the task again.

```json
{"id":1,"status":"completed","result":{"words":3,"characters":14,"letters":12,"digits":0}}
```

| Status | Meaning |
| --- | --- |
| 400 | Malformed JSON, invalid text or invalid task ID |
| 404 | No task exists with that ID |
| 405 | Method is unsupported for the route |
| 408 | Submission was canceled before acceptance, when the client can still receive a response |
| 413 | Request body exceeds 64 KiB |
| 503 | The submission deadline expired while trying to acquire a queue slot, or the pool has stopped accepting tasks |

Application errors are JSON objects such as `{"error":"task not found"}`.

## Worker pool, contexts and shutdown

- The HTTP handler validates the request and calls `Pool.CreateAndSubmit`. Two fixed workers consume task IDs from a single buffered channel with three waiting slots. The handler returns after acceptance and workers perform analysis independently.
- A new HTTP submission waits for a slot using a 250 ms deadline derived from the request context. Workers notify waiting requests when they take items from the queue. A canceled or timed-out submission leaves no task or consumed ID. If the submission is accepted, canceling its HTTP context has no effect on the task.
- The service mutex protects the task map, ID allocation, status changes, and coordination between sending and closing the queue. The analyzer runs outside the lock. The asynchronous lifecycle is `pending → queued → processing → completed`. The HTTP path creates and enqueues atomically, so its first visible state is `queued`. The earlier synchronous `Service.Process` and immediate `Pool.Submit` APIs remain available.
- Press Ctrl+C or send SIGTERM to stop the application. It closes pool submissions first, starts graceful HTTP shutdown, and waits for workers to drain the queue under the same 10-second shutdown deadline. Workers exit when the closed channel is empty. If the deadline expires, the application reports the timeout, force-closes HTTP connections when needed, and exits with an error. In that case accepted tasks may remain unfinished.

## Checks

```sh
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
go build ./...
```

The first command should produce no output. The race test requires a supported platform with cgo and a C compiler.

## Layout

- `cmd/server/main.go` starts the HTTP server and coordinates shutdown.
- `cmd/demo/main.go` runs the concurrent text analysis demo.
- `task/task.go` contains the task model, storage, analysis, and synchronous processing.
- `task/pool.go` handles the bounded queue, workers, submission, and shutdown.
- `task/http.go` defines HTTP routes and JSON handling.
- `task/*_test.go` covers task analysis, concurrent processing, and HTTP integration.
