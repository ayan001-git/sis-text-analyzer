package task

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

var (
	ErrQueueFull  = errors.New("task queue is full")
	ErrPoolClosed = errors.New("worker pool is closed")
)

// Pool processes tasks from a bounded queue using a fixed number of workers.
// The service lock guards closed, queue sends and closure, and task transitions.
type Pool struct {
	service *Service
	queue   chan int
	workers sync.WaitGroup
	closed  bool
	space   chan struct{}
	done    chan struct{}
}

// NewPool starts workerCount workers with queueCapacity waiting slots.
func NewPool(service *Service, workerCount, queueCapacity int) (*Pool, error) {
	if service == nil || service.tasks == nil {
		return nil, errors.New("worker pool requires a service from NewService")
	}
	if workerCount < 2 {
		return nil, errors.New("worker pool requires at least two workers")
	}
	if queueCapacity < 1 {
		return nil, errors.New("task queue capacity must be positive")
	}

	p := &Pool{
		service: service,
		queue:   make(chan int, queueCapacity),
		space:   make(chan struct{}),
		done:    make(chan struct{}),
	}
	p.workers.Add(workerCount)
	for i := 0; i < workerCount; i++ {
		go p.work()
	}
	return p, nil
}

// Submit accepts a pending task without waiting for queue space or its result.
func (p *Pool) Submit(id int) error {
	s := p.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.closed {
		return ErrPoolClosed
	}
	t, err := s.pendingTask(id)
	if err != nil {
		return err
	}

	if queued, ok := p.enqueue(t); ok {
		s.tasks[id] = queued
		return nil
	}
	return fmt.Errorf("%w: id=%d", ErrQueueFull, id)
}

// CreateAndSubmit waits for a queue slot until ctx ends or submissions stop.
// Once accepted, a task runs independently of ctx.
func (p *Pool) CreateAndSubmit(ctx context.Context, text string) (Task, error) {
	if !validText(text) {
		return Task{}, ErrInvalidInput
	}
	s := p.service
	for {
		s.mu.Lock()
		if p.closed {
			s.mu.Unlock()
			return Task{}, ErrPoolClosed
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return Task{}, err
		}
		if queued, ok := p.enqueue(Task{ID: s.nextID, Input: text}); ok {
			s.tasks[queued.ID] = queued
			s.nextID++
			s.mu.Unlock()
			return queued, nil
		}
		// Capture the notification while locked so that a dequeue cannot be missed.
		space := p.space
		s.mu.Unlock()
		select {
		case <-space:
		case <-ctx.Done():
			return Task{}, ctx.Err()
		}
	}
}

// enqueue requires the service write lock. Workers acquire it before reading
// the task, so the caller can save the queued state after sending its ID.
func (p *Pool) enqueue(t Task) (Task, bool) {
	select {
	case p.queue <- t.ID:
		t.Status = Queued
		return t, true
	default:
		return Task{}, false
	}
}

func (p *Pool) work() {
	defer p.workers.Done()
	s := p.service
	for id := range p.queue {
		s.mu.Lock()
		if !p.closed {
			close(p.space)
			p.space = make(chan struct{})
		}
		t := s.tasks[id]
		t.Status = Processing
		s.tasks[id] = t
		s.mu.Unlock()

		s.complete(t)
	}
}

// Stop closes submissions and lets workers drain all accepted tasks.
func (p *Pool) Stop() {
	p.service.mu.Lock()
	defer p.service.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	close(p.queue)
	close(p.space)
	go func() {
		p.workers.Wait()
		close(p.done)
	}()
}

// Shutdown closes submissions and waits for all workers, as in Checkpoint 2.
func (p *Pool) Shutdown() {
	p.Stop()
	<-p.done
}

// ShutdownContext limits how long the caller waits. Accepted work keeps draining.
func (p *Pool) ShutdownContext(ctx context.Context) error {
	p.Stop()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
