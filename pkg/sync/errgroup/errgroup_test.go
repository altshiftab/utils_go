package errgroup

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var (
	errFirst    = errors.New("first error")
	errSecond   = errors.New("second error")
	errExpected = errors.New("expected error")
)

func TestGroupAllSucceed(t *testing.T) {
	t.Parallel()

	group, groupCtx := WithContext(context.Background())

	var counter atomic.Int64
	for range 8 {
		group.Go(func() error {
			counter.Add(1)
			return nil
		})
	}

	if err := group.Wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if counter.Load() != 8 {
		t.Errorf("counter = %d, want 8", counter.Load())
	}

	select {
	case <-groupCtx.Done():
	default:
		t.Error("expected the context to be canceled after Wait")
	}
	if cause := context.Cause(groupCtx); !errors.Is(cause, context.Canceled) {
		t.Errorf("cause = %v, want %v", cause, context.Canceled)
	}
}

func TestGroupFirstErrorWins(t *testing.T) {
	t.Parallel()

	group, groupCtx := WithContext(context.Background())

	group.Go(func() error {
		return errFirst
	})

	// The second function starts only once the first error has canceled
	// the context, so its error cannot be the first.
	group.Go(func() error {
		<-groupCtx.Done()
		return fmt.Errorf("wrapped: %w", errSecond)
	})

	if err := group.Wait(); !errors.Is(err, errFirst) {
		t.Errorf("wait error = %v, want %v", err, errFirst)
	}
	if cause := context.Cause(groupCtx); !errors.Is(cause, errFirst) {
		t.Errorf("cause = %v, want %v", cause, errFirst)
	}
}

func TestGroupErrorCancelsContextBeforeWait(t *testing.T) {
	t.Parallel()

	group, groupCtx := WithContext(context.Background())

	group.Go(func() error {
		return errExpected
	})

	select {
	case <-groupCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("expected the context to be canceled before Wait")
	}

	if err := group.Wait(); !errors.Is(err, errExpected) {
		t.Errorf("wait error = %v, want %v", err, errExpected)
	}
}

func TestGroupParentCancellationPropagates(t *testing.T) {
	t.Parallel()

	parentCtx, parentCancel := context.WithCancel(context.Background())
	group, groupCtx := WithContext(parentCtx)

	group.Go(func() error {
		<-groupCtx.Done()
		return nil
	})

	parentCancel()

	if err := group.Wait(); err != nil {
		t.Errorf("wait: %v", err)
	}
}

func TestZeroValueGroup(t *testing.T) {
	t.Parallel()

	var group Group

	group.Go(func() error {
		return errExpected
	})
	group.Go(func() error {
		return nil
	})

	if err := group.Wait(); !errors.Is(err, errExpected) {
		t.Errorf("wait error = %v, want %v", err, errExpected)
	}
}

func recordPeak(peak *atomic.Int64, value int64) {
	for {
		current := peak.Load()
		if value <= current || peak.CompareAndSwap(current, value) {
			return
		}
	}
}

func TestGroupSetLimit(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name  string
		limit int
		tasks int
	}{
		{name: "one at a time", limit: 1, tasks: 4},
		{name: "fewer slots than tasks", limit: 3, tasks: 8},
		{name: "more slots than tasks", limit: 10, tasks: 4},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var group Group
				group.SetLimit(testCase.limit)

				release := make(chan struct{})
				var started, active, peak atomic.Int64

				launched := make(chan struct{})
				go func() {
					defer close(launched)
					for range testCase.tasks {
						group.Go(func() error {
							started.Add(1)
							recordPeak(&peak, active.Add(1))
							<-release
							active.Add(-1)
							return nil
						})
					}
				}()

				// Every goroutine the limit admits is now blocked on release,
				// and the launcher on a free slot, if it needs one.
				synctest.Wait()
				if got, want := started.Load(), int64(min(testCase.limit, testCase.tasks)); got != want {
					t.Errorf("started before release = %d, want %d", got, want)
				}

				close(release)
				<-launched
				if err := group.Wait(); err != nil {
					t.Fatalf("wait: %v", err)
				}
				if got, want := started.Load(), int64(testCase.tasks); got != want {
					t.Errorf("started = %d, want %d", got, want)
				}
				if got, want := peak.Load(), int64(testCase.limit); got > want {
					t.Errorf("peak active = %d, want at most %d", got, want)
				}
			})
		})
	}
}

func TestGroupTryGo(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		limit        int
		tries        int
		wantAccepted int
	}{
		{name: "no limit", limit: -1, tries: 5, wantAccepted: 5},
		{name: "fewer slots than tries", limit: 2, tries: 5, wantAccepted: 2},
		{name: "limit zero", limit: 0, tries: 5, wantAccepted: 0},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var group Group
				group.SetLimit(testCase.limit)

				release := make(chan struct{})
				accepted := 0
				for range testCase.tries {
					if group.TryGo(func() error {
						<-release
						return nil
					}) {
						accepted++
					}
				}
				if accepted != testCase.wantAccepted {
					t.Errorf("accepted = %d, want %d", accepted, testCase.wantAccepted)
				}

				close(release)
				if err := group.Wait(); err != nil {
					t.Fatalf("wait: %v", err)
				}

				// The slots are free again once their goroutines have returned.
				if got, want := group.TryGo(func() error { return nil }), testCase.limit != 0; got != want {
					t.Errorf("TryGo after Wait = %t, want %t", got, want)
				}
				if err := group.Wait(); err != nil {
					t.Fatalf("second wait: %v", err)
				}
			})
		})
	}
}

func TestGroupSetLimitWhileActive(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		limit     int
		wantPanic bool
	}{
		{name: "raise the limit", limit: 2, wantPanic: true},
		{name: "block new goroutines", limit: 0, wantPanic: true},
		{name: "remove the limit", limit: -1, wantPanic: false},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var group Group
				group.SetLimit(1)

				release := make(chan struct{})
				group.Go(func() error {
					<-release
					return nil
				})

				panicked := false
				func() {
					defer func() { panicked = recover() != nil }()
					group.SetLimit(testCase.limit)
				}()
				if panicked != testCase.wantPanic {
					t.Errorf("panicked = %t, want %t", panicked, testCase.wantPanic)
				}

				// The active goroutine gives its slot back to the semaphore it
				// took it from, whatever the limit is now, so Wait returns.
				close(release)
				if err := group.Wait(); err != nil {
					t.Fatalf("wait: %v", err)
				}
			})
		})
	}
}
