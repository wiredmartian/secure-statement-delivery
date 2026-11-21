package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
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
