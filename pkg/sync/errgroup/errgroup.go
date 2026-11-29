// Package errgroup provides synchronization, error propagation, context
// cancellation and a concurrency limit for groups of goroutines working on
// subtasks of a common task, mirroring the golang.org/x/sync/errgroup API.
package errgroup

import (
	"context"
	"fmt"
	"sync"
)

// Group is a collection of goroutines working on subtasks of a common
// task. The zero value is valid, has no limit on the number of active
// goroutines, and does not cancel a context on error. A Group must not be
// reused for different tasks.
type Group struct {
	cancel func(error)

	waitGroup sync.WaitGroup

	// semaphore holds one token per active goroutine; nil means no limit.
	semaphore chan struct{}

	errOnce sync.Once
	err     error
}

// WithContext returns a new Group and an associated context derived from
// ctx. The derived context is canceled the first time a function passed
// to Go returns a non-nil error or the first time Wait returns,
// whichever occurs first; the error is available via context.Cause.
func WithContext(ctx context.Context) (*Group, context.Context) {
	ctx, cancel := context.WithCancelCause(ctx)
	return &Group{cancel: cancel}, ctx
}

// SetLimit limits the number of active goroutines in the group to at most
// limit. A negative limit removes the limit; a limit of zero prevents any
// goroutine from being added.
//
// SetLimit panics when changing to a non-negative limit while goroutines
// in the group are active, and must not be called concurrently with Go
// or TryGo.
func (group *Group) SetLimit(limit int) {
	if limit < 0 {
		group.semaphore = nil
		return
	}
	if active := len(group.semaphore); active != 0 {
		panic(fmt.Sprintf("errgroup: modify limit while %d goroutines in the group are still active", active))
	}
	group.semaphore = make(chan struct{}, limit)
}

// Go calls the given function in a new goroutine, blocking until that can
// be done without exceeding the group's limit. The first call to return a
// non-nil error cancels the group's context, if the group was created by
// calling WithContext; its error will be returned by Wait.
func (group *Group) Go(function func() error) {
	semaphore := group.semaphore
	if semaphore != nil {
		semaphore <- struct{}{}
	}
	group.start(semaphore, function)
}

// TryGo calls the given function in a new goroutine only if that can be
// done without exceeding the group's limit, and reports whether it did.
// The first call to return a non-nil error cancels the group's context, if
// the group was created by calling WithContext; its error will be
// returned by Wait.
func (group *Group) TryGo(function func() error) bool {
	semaphore := group.semaphore
	if semaphore != nil {
		select {
		case semaphore <- struct{}{}:
		default:
			return false
		}
	}
	group.start(semaphore, function)
	return true
}

// start runs function in the wait group, giving its token back to the
// semaphore it was taken from, so a limit changed meanwhile cannot strand
// it.
func (group *Group) start(semaphore chan struct{}, function func() error) {
	group.waitGroup.Go(func() {
		if semaphore != nil {
			defer func() { <-semaphore }()
		}
		if err := function(); err != nil {
			group.errOnce.Do(func() {
				group.err = err
				if group.cancel != nil {
					group.cancel(group.err)
				}
			})
		}
	})
}

// Wait blocks until all function calls from the Go and TryGo methods have
// returned, then returns the first non-nil error (if any) from them. It
// cancels the group's context, if the group was created by calling
// WithContext.
func (group *Group) Wait() error {
	group.waitGroup.Wait()

	if group.cancel != nil {
		group.cancel(group.err)
	}

	return group.err
}
