package shuttle

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAwaitCompletionRace(t *testing.T) {
	t.Run("completed during decision", func(t *testing.T) {
		done := make(chan int, 1)
		canceled := make(chan struct{})
		got, err := AwaitCompletion(context.Background(), done, time.Millisecond, func(ctx context.Context, _ time.Duration) (bool, error) {
			done <- 7
			<-ctx.Done()
			close(canceled)
			return true, nil
		})
		if got != 7 || err != nil {
			t.Fatal(got, err)
		}
		select {
		case <-canceled:
		case <-time.After(time.Second):
			t.Fatal("decision not canceled")
		}
	})
	t.Run("owner cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := AwaitCompletion(ctx, make(chan int), time.Millisecond, func(q context.Context, _ time.Duration) (bool, error) { cancel(); <-q.Done(); return false, q.Err() })
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
