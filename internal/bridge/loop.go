/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package bridge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// MinEvery is the least time between two passes that nobody asked for. A pull writes one file in far less, so a file that both saw the same is
// not one that is being written.
const MinEvery = 5 * time.Second

// ErrStopped is the answer to one who asks for a pass after the end of the loop.
var ErrStopped = errors.New("the bridge is stopped")

// Loop makes the passes of a bridge, one after the other: one at its start, one after each time that it is asked, and one when nothing
// happened for a while.
type Loop struct {
	bridge  *Bridge
	every   time.Duration
	after   func(Result, error)
	asks    chan ask
	stopped chan struct{}
}

type ask struct {
	// ctx ends when the one who asked no longer waits.
	ctx    context.Context
	answer chan error
}

// NewLoop makes a loop with a time between two passes. after is told how each pass went, and can be nil.
func NewLoop(b *Bridge, every time.Duration, after func(Result, error)) (*Loop, error) {
	if every < MinEvery {
		return nil, fmt.Errorf("the time between two passes is %s, and the least is %s", every, MinEvery)
	}
	if after == nil {
		after = func(Result, error) {}
	}
	return &Loop{bridge: b, every: every, after: after, asks: make(chan ask), stopped: make(chan struct{})}, nil
}

// Ask waits for a pass that began after the call, and gives what the agent is told: nil when the application has what is in Git. A pass that is
// under way does not count, since it may have read the files before the pull. The pass goes on when the caller stops waiting, and the one who
// asks again gets what it left.
//
// The context has to end as soon as the agent no longer waits, because its pulls go on then. The one of an HTTP request does so only once the body
// of the request was read to its end.
func (l *Loop) Ask(ctx context.Context) error {
	a := ask{ctx: ctx, answer: make(chan error, 1)}
	select {
	case l.asks <- a:
	case <-l.stopped:
		return ErrStopped
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-a.answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run makes the passes until the context ends. A pass that is under way then goes on to its end, because an import that is cut off leaves an object
// that is neither the old one nor the new one. It is called once.
func (l *Loop) Run(ctx context.Context) {
	defer close(l.stopped)
	timer := time.NewTimer(0)
	defer timer.Stop()
	early := false
	for {
		var asked []ask
		select {
		case <-ctx.Done():
		case a := <-l.asks:
			asked = l.others(a)
		case <-timer.C:
			asked = l.others()
		}
		if ctx.Err() != nil {
			answer(asked, ErrStopped)
			return
		}
		result, err := l.bridge.Pass(context.WithoutCancel(ctx), whole(asked))
		l.after(result, err)
		if err == nil {
			err = result.Answer()
		}
		answer(asked, err)

		// Never two early ones in a row by itself: an application that changes an object all the time is asked half as often again and no more.
		wait := l.every
		if early = result.soon() && (len(asked) > 0 || !early); early {
			wait = MinEvery
		}
		timer.Reset(wait)
	}
}

// others gives the asks and all others that wait now, which one pass answers.
func (l *Loop) others(asked ...ask) []ask {
	for {
		select {
		case a := <-l.asks:
			asked = append(asked, a)
		default:
			return asked
		}
	}
}

func answer(asked []ask, err error) {
	for _, a := range asked {
		a.answer <- err
	}
}

// whole says for a pass whether one who asked for it still waits, and is nil when nobody asked.
func whole(asked []ask) func() bool {
	if len(asked) == 0 {
		return nil
	}
	return func() bool {
		for _, a := range asked {
			if a.ctx.Err() == nil {
				return true
			}
		}
		return false
	}
}
