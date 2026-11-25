package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestPoolRunsJobsAndSurvivesPanics(t *testing.T) {
	var done atomic.Int32
	p := New(2, 10, func(_ context.Context, id uuid.UUID) error {
		defer done.Add(1)
		switch done.Load() % 3 {
		case 0:
			panic("boom")
		case 1:
			return errors.New("failed")
		}
		return nil
	}, discard)
	p.Start()
	for range 6 {
		if !p.Enqueue(uuid.New()) {
			t.Fatal("enqueue failed")
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for done.Load() < 6 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if done.Load() != 6 {
		t.Fatalf("ran %d of 6 jobs", done.Load())
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.Enqueue(uuid.New()) {
		t.Fatal("enqueue must fail after shutdown")
	}
}

func TestEnqueueDoesNotBlockWhenFull(t *testing.T) {
	p := New(1, 1, func(context.Context, uuid.UUID) error { return nil }, discard) // not started
	if !p.Enqueue(uuid.New()) {
		t.Fatal("first enqueue should fit")
	}
	if p.Enqueue(uuid.New()) {
		t.Fatal("second enqueue should report a full queue")
	}
}

func TestShutdownCancelsSlowJobsAfterDeadline(t *testing.T) {
	started := make(chan struct{})
	p := New(1, 1, func(ctx context.Context, _ uuid.UUID) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, discard)
	p.Start()
	p.Enqueue(uuid.New())
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := p.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestShutdownWaitsForRunningJobs(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	var finished atomic.Bool
	p := New(1, 1, func(ctx context.Context, _ uuid.UUID) error {
		close(started)
		<-release
		finished.Store(ctx.Err() == nil) // the job's context is not cancelled mid-run
		return nil
	}, discard)
	p.Start()
	p.Enqueue(uuid.New())
	<-started

	done := make(chan error)
	go func() { done <- p.Shutdown(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned (%v) while a job was still running", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !finished.Load() {
		t.Fatal("running job did not finish normally")
	}
}

func TestConcurrencyIsBounded(t *testing.T) {
	const workers = 3
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	p := New(workers, 20, func(context.Context, uuid.UUID) error {
		defer wg.Done()
		n := running.Add(1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		running.Add(-1)
		return nil
	}, discard)
	p.Start()
	for range 12 {
		wg.Add(1)
		p.Enqueue(uuid.New())
	}
	wg.Wait()
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := peak.Load(); got != workers {
		t.Fatalf("peak concurrency %d, want %d", got, workers)
	}
}
