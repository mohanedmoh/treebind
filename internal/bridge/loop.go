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
	"sync/atomic"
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
	people  chan personAsk
	stopped chan struct{}
	// began is when the pass that is under way did, and nil between two.
	began atomic.Pointer[time.Time]
}

type ask struct {
	// ctx ends when the one who asked no longer waits.
	ctx    context.Context
	answer chan error
}

type personAsk struct {
	ctx    context.Context
	take   map[string]Winner
	answer chan personAnswer
}

type personAnswer struct {
	result Result
	err    error
}

// NewLoop makes a loop with a time between two passes. after is told how each pass went, and can be nil.
func NewLoop(b *Bridge, every time.Duration, after func(Result, error)) (*Loop, error) {
	if every < MinEvery {
		return nil, fmt.Errorf("the time between two passes is %s, and the least is %s", every, MinEvery)
	}
	if after == nil {
		after = func(Result, error) {}
	}
	return &Loop{bridge: b, every: every, after: after, asks: make(chan ask), people: make(chan personAsk), stopped: make(chan struct{})}, nil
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

// AskForPerson waits for a pass that is made for a person, who took a side of some objects (see Bridge.PassForPerson), and gives what it did. It begins
// some seconds after the one before, and those that the agent asks for go first. When the context ends before that, nothing is taken.
func (l *Loop) AskForPerson(ctx context.Context, take map[string]Winner) (Result, error) {
	a := personAsk{ctx: ctx, take: take, answer: make(chan personAnswer, 1)}
	select {
	case l.people <- a:
	case <-l.stopped:
		return Result{}, ErrStopped
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	select {
	case got := <-a.answer:
		return got.result, got.err
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

// Run makes the passes until the context ends. A pass that is under way then goes on to its end, because an import that is cut off leaves an object
// that is neither the old one nor the new one. It is called once.
func (l *Loop) Run(ctx context.Context) {
	defer close(l.stopped)
	timer := time.NewTimer(0)
	defer timer.Stop()
	early := false
	// person is the one whose pass is the next on the timer, and ended is when the last pass did.
	var person *personAsk
	var ended time.Time
	for {
		var asked []ask
		people := l.people
		if person != nil {
			people = nil
		}
		select {
		case <-ctx.Done():
		case a := <-l.asks:
			asked = l.others(a)
		case p := <-people:
			person = &p
			timer.Reset(MinEvery - time.Since(ended))
			continue
		case <-timer.C:
			asked = l.others()
		}
		if ctx.Err() != nil {
			answer(asked, ErrStopped)
			if person != nil {
				person.answer <- personAnswer{err: ErrStopped}
			}
			return
		}
		if person != nil && person.ctx.Err() != nil {
			person = nil
		}
		var result Result
		var err error
		now := time.Now()
		l.began.Store(&now)
		if len(asked) == 0 && person != nil {
			result, err = l.bridge.PassForPerson(context.WithoutCancel(ctx), person.take)
			person.answer <- personAnswer{result, err}
			person = nil
		} else {
			result, err = l.bridge.Pass(context.WithoutCancel(ctx), whole(asked))
		}
		l.began.Store(nil)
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
		if ended = time.Now(); person != nil {
			wait = MinEvery
		}
		timer.Reset(wait)
	}
}

// Running says for how long the pass that is under way has been, and is 0 between two.
func (l *Loop) Running() time.Duration {
	if began := l.began.Load(); began != nil {
		return time.Since(*began)
	}
	return 0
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
