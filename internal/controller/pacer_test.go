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

package controller

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// listedTreebinds is a reader of the Treebinds of a test, which counts how often it is asked.
type listedTreebinds struct {
	client.Reader
	mu    sync.Mutex
	list  []treebindv1alpha1.Treebind
	err   error
	lists int
}

func (l *listedTreebinds) List(_ context.Context, into client.ObjectList, _ ...client.ListOption) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lists++
	if l.err != nil {
		return l.err
	}
	into.(*treebindv1alpha1.TreebindList).Items = slices.Clone(l.list)
	return nil
}

func (l *listedTreebinds) set(list []treebindv1alpha1.Treebind, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list, l.err = list, err
}

func (l *listedTreebinds) asked() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lists
}

// pacerOf is a Pacer of the list, with 600 polls a minute for each host, on the clock.
func pacerOf(list *listedTreebinds, clock *fakeClock) *Pacer {
	return &Pacer{Reader: list, Budget: HostBudget{PollsPerMinute: 600}, now: clock.Now}
}

// wantFloor asks the pacer for the floor of the first of the Treebinds and compares it.
func wantFloor(t *testing.T, p *Pacer, of treebindv1alpha1.Treebind, want time.Duration) {
	t.Helper()
	got, err := p.FloorOf(t.Context(), &of)
	if err != nil || got != want {
		t.Errorf("FloorOf = %v, %v, want %v", got, err, want)
	}
}

func TestAPacerCountsBeforeItAnswersAndThenOnlyAfterTenSeconds(t *testing.T) {
	clock := newFakeClock()
	list := &listedTreebinds{}
	list.set(pollers("a", paceURL, 30*time.Second, 1000), nil)
	p := pacerOf(list, clock)

	wantFloor(t, p, list.list[0], 100*time.Second)
	clock.Advance(recountAfter - time.Second)
	wantFloor(t, p, list.list[0], 100*time.Second)
	if n := list.asked(); n != 1 {
		t.Errorf("the Treebinds were listed %d times within %v, want once", n, recountAfter)
	}
	clock.Advance(time.Second)
	wantFloor(t, p, list.list[0], 100*time.Second)
	if n := list.asked(); n != 2 {
		t.Errorf("the Treebinds were listed %d times after %v, want twice", n, recountAfter)
	}
}

func TestAPacerThatCannotListKeepsTheLastCountAndHasNoneToStartWith(t *testing.T) {
	clock := newFakeClock()
	list := &listedTreebinds{}
	treebinds := pollers("a", paceURL, 30*time.Second, 1000)
	list.set(treebinds, errors.New("the cache is not ready"))
	p := pacerOf(list, clock)

	if floor, err := p.FloorOf(t.Context(), &treebinds[0]); err == nil {
		t.Errorf("FloorOf = %v with no count and a list that fails, want an error and not no floor", floor)
	}

	list.set(treebinds, nil)
	wantFloor(t, p, treebinds[0], 100*time.Second)
	clock.Advance(recountAfter)
	list.set(nil, errors.New("the cache is gone"))
	wantFloor(t, p, treebinds[0], 100*time.Second)
}

func TestNoPacerAndAHostWithNoBudgetGiveNoFloor(t *testing.T) {
	treebinds := pollers("a", paceURL, 30*time.Second, 1000)
	var none *Pacer
	wantFloor(t, none, treebinds[0], 0)

	list := &listedTreebinds{}
	list.set(treebinds, nil)
	p := pacerOf(list, newFakeClock())
	p.Budget = HostBudget{}
	wantFloor(t, p, treebinds[0], 0)
}

// A Treebind that is slower than the floor of its group keeps what it asks for: the floor changes nothing for it.
func TestATreebindThatIsSlowerThanTheFloorIsNotGivenOne(t *testing.T) {
	list := &listedTreebinds{}
	treebinds := append(pollers("a", paceURL, 30*time.Second, 1000), pollers("a", paceURL, 10*time.Minute, 1)...)
	// One whose interval is the floor itself.
	list.set(append(treebinds, pollers("a", paceURL, 101*time.Second, 1)...), nil)
	p := pacerOf(list, newFakeClock())

	wantFloor(t, p, list.list[0], 101*time.Second)
	wantFloor(t, p, list.list[1000], 0)
	wantFloor(t, p, list.list[1001], 0)
}

// A Treebind that is being deleted asks for nothing, so it is given no floor while the others of its namespace have one.
func TestATreebindThatIsBeingDeletedIsNotGivenAFloor(t *testing.T) {
	list := &listedTreebinds{}
	list.set(pollers("a", paceURL, 30*time.Second, 1000), nil)
	p := pacerOf(list, newFakeClock())
	gone := list.list[0]
	now := metav1.Now()
	gone.DeletionTimestamp = &now

	wantFloor(t, p, list.list[1], 100*time.Second)
	wantFloor(t, p, gone, 0)
}

// A floor that rises is told higher than it is counted and one that falls a little is kept, per namespace and host.
func TestAPacerPublishesItsFloorInSteps(t *testing.T) {
	clock := newFakeClock()
	list := &listedTreebinds{}
	list.set(pollers("a", paceURL, 30*time.Second, 1000), nil)
	p := pacerOf(list, clock)
	wantFloor(t, p, list.list[0], 100*time.Second)

	recount := func(count int) {
		list.set(pollers("a", paceURL, 30*time.Second, count), nil)
		clock.Advance(recountAfter)
	}
	recount(1010) // counted 101s
	wantFloor(t, p, list.list[0], 112*time.Second)
	recount(1000) // counted 100s, a tenth and more under what was told
	wantFloor(t, p, list.list[0], 112*time.Second)
	recount(700) // counted 70s
	wantFloor(t, p, list.list[0], 70*time.Second)
}

// Adding and removing one Treebind at the very edge of the budget does not turn the floor on and off: a host that had one
// keeps it until what it is asked is nine tenths of the budget.
func TestAFloorEndsOnlyWellUnderTheBudget(t *testing.T) {
	clock := newFakeClock()
	list := &listedTreebinds{}
	list.set(pollers("a", paceURL, 30*time.Second, 301), nil)
	p := pacerOf(list, clock)
	wantFloor(t, p, list.list[0], 31*time.Second)

	recount := func(count int) {
		list.set(pollers("a", paceURL, 30*time.Second, count), nil)
		clock.Advance(recountAfter)
	}
	recount(285) // 570 polls a minute: within the budget, and above nine tenths of it
	wantFloor(t, p, list.list[0], 31*time.Second)
	recount(270) // 540 polls a minute, nine tenths
	wantFloor(t, p, list.list[0], 0)
	recount(285)
	wantFloor(t, p, list.list[0], 0)
}

// The floor that a host keeps within its budget is not the one of a busier time: it falls with the demand.
func TestAFloorThatIsKeptUnderTheBudgetFallsWithTheDemand(t *testing.T) {
	clock := newFakeClock()
	list := &listedTreebinds{}
	list.set(pollers("a", paceURL, 30*time.Second, 1000), nil)
	p := pacerOf(list, clock)
	wantFloor(t, p, list.list[0], 100*time.Second)

	// 570 polls a minute: within the budget and above nine tenths of it, where 100s would leave 171 of the 600.
	list.set(pollers("a", paceURL, 30*time.Second, 285), nil)
	clock.Advance(recountAfter)
	wantFloor(t, p, list.list[0], 32*time.Second)
}

// A namespace that comes to ask for less than its share of a host that others keep over its budget keeps its interval again,
// also one that asks for more than its share of nine tenths of the budget.
func TestANamespaceThatComesUnderItsShareLosesItsFloor(t *testing.T) {
	clock := newFakeClock()
	list := &listedTreebinds{}
	big := pollers("b", paceURL, 30*time.Second, 500)
	list.set(append(pollers("a", paceURL, 30*time.Second, 500), big...), nil)
	p := pacerOf(list, clock)
	wantFloor(t, p, list.list[0], 100*time.Second)

	// 280 polls a minute of the 300 that a may make, next to 1,000 of b.
	small := pollers("a", paceURL, 30*time.Second, 140)
	list.set(append(small, big...), nil)
	clock.Advance(recountAfter)
	wantFloor(t, p, small[0], 0)
	wantFloor(t, p, big[0], 100*time.Second) // counted 94s, which is no fifth less
}

// A namespace whose Treebinds all leave a host leaves its floor behind: one that it makes there later is counted anew, and
// is not given the floor of before.
func TestAFloorOfANamespaceThatLeftItsHostIsForgotten(t *testing.T) {
	clock := newFakeClock()
	list := &listedTreebinds{}
	stays := pollers("b", paceURL, 30*time.Second, 285)
	list.set(append(pollers("a", paceURL, 30*time.Second, 200), stays[:200]...), nil)
	p := pacerOf(list, clock)
	wantFloor(t, p, list.list[0], 40*time.Second)

	// a is gone, and b alone keeps the host above nine tenths of its budget, so b keeps its floor.
	list.set(stays, nil)
	clock.Advance(recountAfter)
	wantFloor(t, p, stays[0], 40*time.Second)

	back := pollers("a", paceURL, 30*time.Second, 1)
	list.set(append(back, stays[1:]...), nil)
	clock.Advance(recountAfter)
	wantFloor(t, p, back[0], 0)
}
