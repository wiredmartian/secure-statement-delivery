// Package worker runs an in-process goroutine pool that processes queued
// job IDs. The queue is a buffered channel; Postgres remains the source of
// truth, so a job lost to a full queue or a restart is re-queued by the
// statement sweeper rather than dropped.
package worker

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/google/uuid"
)

// Handler processes one job. It must be idempotent: the same ID can be
// delivered more than once.
type Handler func(ctx context.Context, id uuid.UUID) error

type Pool struct {
	jobs        chan uuid.UUID
	stop        chan struct{}
	handler     Handler
	concurrency int
	log         *slog.Logger

	wg         sync.WaitGroup
	jobCtx     context.Context
	cancelJobs context.CancelFunc
	stopOnce   sync.Once
}

func New(concurrency, queueSize int, h Handler, log *slog.Logger) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	return &Pool{
		jobs:        make(chan uuid.UUID, queueSize),
		stop:        make(chan struct{}),
		handler:     h,
		concurrency: max(1, concurrency),
		log:         log,
		jobCtx:      ctx,
		cancelJobs:  cancel,
	}
}

// Start launches the workers.
func (p *Pool) Start() {
	for range p.concurrency {
		p.wg.Add(1)
		go p.loop()
	}
}

// Enqueue adds a job without blocking. It returns false if the queue is full
// or the pool is shutting down.
func (p *Pool) Enqueue(id uuid.UUID) bool {
	select {
	case <-p.stop:
		return false
	default:
	}
	select {
	case p.jobs <- id:
		return true
	default:
		return false
	}
}

// Shutdown stops taking new jobs and waits for running ones to finish. If ctx
// expires first, running jobs are cancelled.
func (p *Pool) Shutdown(ctx context.Context) error {
	p.stopOnce.Do(func() { close(p.stop) })
	done := make(chan struct{})
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
		p.cancelJobs()
		return nil
	case <-ctx.Done():
		p.cancelJobs()
		<-done
		return ctx.Err()
	}
}

func (p *Pool) loop() {
	defer p.wg.Done()
	for {
		select {
		case <-p.stop:
			return
		case id := <-p.jobs:
			p.run(id)
		}
	}
}

func (p *Pool) run(id uuid.UUID) {
	defer func() {
		if r := recover(); r != nil {
			p.log.Error("job panicked", "job_id", id, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	if err := p.handler(p.jobCtx, id); err != nil {
		p.log.Error("job failed", "job_id", id, "error", err)
	}
}
