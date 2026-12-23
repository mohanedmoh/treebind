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

package hook

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

var errBoom = errors.New("boom")

// changed is the path that the tests say is about to be committed.
const changed = "a.json"

// recorder is a hook that says it ran, in the order that the hooks ran in.
func recorder(ran *[]string, name string) Func {
	return func(_ context.Context, event Event) error {
		*ran = append(*ran, name+"@"+string(event.Point))
		return nil
	}
}

func TestHooksOfAPointRunInTheOrderThatTheyWereAdded(t *testing.T) {
	var ran []string
	var set Set
	for _, name := range []string{"first", "second", "third"} {
		if err := set.Add(BeforeCommit, name, recorder(&ran, name)); err != nil {
			t.Fatal(err)
		}
	}

	if err := set.Run(t.Context(), Event{Point: BeforeCommit}); err != nil {
		t.Fatal(err)
	}

	if want := []string{"first@BeforeCommit", "second@BeforeCommit", "third@BeforeCommit"}; !slices.Equal(ran, want) {
		t.Errorf("ran %v, want %v", ran, want)
	}
}

func TestAPointRunsOnlyItsOwnHooks(t *testing.T) {
	var ran []string
	var set Set
	_ = set.Add(AfterPull, "import", recorder(&ran, "import"))
	_ = set.Add(BeforeCommit, "export", recorder(&ran, "export"))

	_ = set.Run(t.Context(), Event{Point: AfterPull})

	if want := []string{"import@AfterPull"}; !slices.Equal(ran, want) {
		t.Errorf("ran %v, want only the hook of AfterPull", ran)
	}
	if !set.Has(AfterPull) || !set.Has(BeforeCommit) {
		t.Error("Has says that a point with a hook has none")
	}
}

func TestAHookIsGivenTheEventAndAFailureStopsTheRunAndNamesTheHook(t *testing.T) {
	var ran []string
	var set Set
	_ = set.Add(BeforeCommit, "export", func(_ context.Context, event Event) error {
		ran = append(ran, "export:"+event.Dir+":"+event.Paths[0])
		return errBoom
	})
	_ = set.Add(BeforeCommit, "later", recorder(&ran, "later"))

	err := set.Run(t.Context(), Event{Point: BeforeCommit, Dir: "/data", Paths: []string{changed}})

	var failure *Error
	if !errors.As(err, &failure) || failure.Point != BeforeCommit || failure.Name != "export" || !errors.Is(err, errBoom) {
		t.Fatalf("error = %v, want a failure of the hook export of BeforeCommit that wraps %v", err, errBoom)
	}
	if want := []string{"export:/data:a.json"}; !slices.Equal(ran, want) {
		t.Errorf("ran %v, want the first hook, given the event, and not the one after the failure", ran)
	}
	if want := `the hook "export" of BeforeCommit failed: boom`; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
}

// A hook may keep the paths that it was given and change them, and none after it sees the change.
func TestAHookCannotChangeWhatTheNextHookIsGiven(t *testing.T) {
	var set Set
	var seen []string
	_ = set.Add(BeforeCommit, "first", func(_ context.Context, event Event) error {
		event.Paths[0] = "changed"
		return nil
	})
	_ = set.Add(BeforeCommit, "second", func(_ context.Context, event Event) error {
		seen = event.Paths
		return nil
	})

	_ = set.Run(t.Context(), Event{Point: BeforeCommit, Paths: []string{changed}})

	if !slices.Equal(seen, []string{changed}) {
		t.Errorf("the second hook was given %v, want the paths as the loop made them", seen)
	}
}

func TestAHookCannotChangeTheChangedFilesThatTheNextHookIsGiven(t *testing.T) {
	var set Set
	var seen []string
	_ = set.Add(AfterPull, "first", func(_ context.Context, event Event) error {
		event.Changed[0] = "another"
		return nil
	})
	_ = set.Add(AfterPull, "second", func(_ context.Context, event Event) error {
		seen = event.Changed
		return nil
	})

	_ = set.Run(t.Context(), Event{Point: AfterPull, Changed: []string{changed}})

	if !slices.Equal(seen, []string{changed}) {
		t.Errorf("the second hook was given %v, want the files as the loop made them", seen)
	}
}

func TestAHookThatPanicsFailsAndDoesNotTakeTheAgentDown(t *testing.T) {
	var set Set
	_ = set.Add(AfterPull, "import", func(context.Context, Event) error { panic("not an error") })

	err := set.Run(t.Context(), Event{Point: AfterPull})

	var failure *Error
	if !errors.As(err, &failure) || failure.Name != "import" {
		t.Errorf("error = %v, want a failure of the hook import", err)
	}
}

// A hook that does not end is ended when its time is up, and says so, and the loop goes on within what it promised.
func TestAHookIsGivenNoMoreTimeThanTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var set Set
		_ = set.Add(AfterPull, "slow", func(ctx context.Context, _ Event) error {
			<-ctx.Done()
			return ctx.Err()
		})
		start := time.Now()

		err := set.Run(context.Background(), Event{Point: AfterPull})

		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != Timeout {
			t.Errorf("error = %v after %v, want the deadline after %v", err, time.Since(start), Timeout)
		}
	})
}

// The minute is the minute of the point, and a hook that is left with none is not started: it is named, as the one that was not done.
func TestAHookIsNotStartedWhenTheTimeOfThePointIsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var set Set
		var started []string
		_ = set.Add(AfterPull, "slow", func(ctx context.Context, _ Event) error {
			started = append(started, "slow")
			<-ctx.Done()
			return nil
		})
		_ = set.Add(AfterPull, "next", func(context.Context, Event) error {
			started = append(started, "next")
			return nil
		})

		err := set.Run(context.Background(), Event{Point: AfterPull})

		var failure *Error
		if !errors.As(err, &failure) || failure.Name != "next" || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v, want the failure of the hook that was not started, for the time that was over", err)
		}
		if !slices.Equal(started, []string{"slow"}) {
			t.Errorf("started %v, want only the hook that had time", started)
		}
	})
}

func TestAHookThatIsAskedToStopSaysSo(t *testing.T) {
	var set Set
	_ = set.Add(AfterPull, "import", func(ctx context.Context, _ Event) error { return ctx.Err() })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := set.Run(ctx, Event{Point: AfterPull}); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
}

func TestAHookThatCannotBeAddedIsRefused(t *testing.T) {
	var set Set
	ok := func(context.Context, Event) error { return nil }
	if err := set.Add(AfterPull, "import", ok); err != nil {
		t.Fatal(err)
	}
	for what, err := range map[string]error{
		"a point that the loop does not have": set.Add("AfterPush", "x", ok),
		"no name":                             set.Add(AfterPull, "", ok),
		"no code":                             set.Add(AfterPull, "y", nil),
		"a name that the point has already":   set.Add(AfterPull, "import", ok),
	} {
		if err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	if err := set.Add(BeforeCommit, "import", ok); err != nil {
		t.Errorf("the name of a hook of another point was refused: %v", err)
	}
}

// A set that was never made has no hooks, which is every agent that has no adapter.
func TestASetThatWasNeverMadeRunsNothing(t *testing.T) {
	var set *Set
	if set.Has(AfterPull) {
		t.Error("a nil set has a hook")
	}
	if err := set.Run(t.Context(), Event{Point: AfterPull}); err != nil {
		t.Errorf("error = %v, want none", err)
	}
}

func TestTheAgentHasTheTwoPointsThatTheRequirementNames(t *testing.T) {
	if got := Points(); !slices.Equal(got, []Point{AfterPull, BeforeCommit}) {
		t.Errorf("points = %v, want AfterPull and BeforeCommit (NFR-13)", got)
	}
}
