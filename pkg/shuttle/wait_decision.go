package shuttle

import (
	"context"
	"errors"
	"time"
)

// WaitDecision is provided by the owner of the call. No executor, command or
// parameters are passed to it: it cannot replay the operation.
type WaitDecision func(context.Context, time.Duration) (kill bool, err error)
type waitDecisionKey struct{}

func WithWaitDecision(ctx context.Context, fn WaitDecision) context.Context {
	return context.WithValue(ctx, waitDecisionKey{}, fn)
}
func WaitDecisionFrom(ctx context.Context) WaitDecision {
	fn, _ := ctx.Value(waitDecisionKey{}).(WaitDecision)
	return fn
}

var ErrKillRequested = errors.New("model requested cancellation")

// AwaitCompletion waits on one running operation. An actual exit takes priority
// over a decision in flight. The owner must stop/reap its work on a non-nil stop.
func AwaitCompletion[T any](ctx context.Context, done <-chan T, interval time.Duration, decide WaitDecision) (value T, stop error) {
	start := time.Now()
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case value = <-done:
			return value, nil
		case <-ctx.Done():
			return value, ctx.Err()
		case <-timer.C:
		}
		q, cancel := context.WithCancel(ctx)
		answer := make(chan error, 1)
		go func() {
			kill, err := decide(q, time.Since(start))
			if err == nil && kill {
				err = ErrKillRequested
			}
			answer <- err
		}()
		select {
		case value = <-done:
			cancel()
			<-answer // join the canceled decision before releasing call-owned state
			return value, nil
		case <-ctx.Done():
			cancel()
			<-answer
			return value, ctx.Err()
		case err := <-answer:
			cancel()
			select {
			case value = <-done:
				return value, nil
			default:
			}
			if err != nil {
				return value, err
			}
			timer.Reset(interval)
		}
	}
}
