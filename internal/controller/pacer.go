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
	"fmt"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// recountAfter is how old a count of the floors is before it is made again, at the next call that asks for one.
const recountAfter = 10 * time.Second

// Pacer says the floor under the pull interval of each Treebind, from a count of all of them (docs/adr/0091). It counts
// when it is asked and the last count is old, so there is nothing to start or stop, and a leader that has not counted yet
// counts before it answers. It is safe for concurrent use. A nil Pacer gives no floor.
type Pacer struct {
	// Reader lists the Treebinds. It is the cache of the manager, so that a count costs the API server nothing.
	Reader client.Reader
	// Budget is the budget of each Git host.
	Budget HostBudget

	// now is time.Now unless a test replaces it.
	now func() time.Time

	mu      sync.Mutex
	counted time.Time
	// groups is the floor of each group that had one at the last count, and nil before the first.
	groups map[paceGroup]groupFloor
}

// groupFloor is what the floor of a group was counted as and what it is told as (publishedFloor).
type groupFloor struct {
	computed, published time.Duration
}

// FloorOf is the floor under the pull interval of the Treebind, and zero when it is not slowed: its host is within the
// budget, its namespace gets what it asks of it, or it asks for no more often than the floor would let it. It is an error
// when the Treebinds could never be listed, so that no floor of zero is written for one that may have one.
func (p *Pacer) FloorOf(ctx context.Context, treebind *treebindv1alpha1.Treebind) (time.Duration, error) {
	if p == nil {
		return 0, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.groups == nil || p.clock().Sub(p.counted) >= recountAfter {
		// A list that fails keeps the last count.
		if err := p.count(ctx); err != nil && p.groups == nil {
			return 0, fmt.Errorf("count the Treebinds of the Git hosts: %w", err)
		}
	}
	host := gitHostOf(treebind.Spec.Repository.URL)
	if treebind.DeletionTimestamp != nil {
		return 0, nil
	}
	floor := p.groups[paceGroup{namespace: treebind.Namespace, host: host}]
	if floor.computed <= syncInterval(treebind) {
		return 0, nil
	}
	return floor.published, nil
}

// count counts the floors of all Treebinds. The caller holds the lock.
func (p *Pacer) count(ctx context.Context) error {
	var treebinds treebindv1alpha1.TreebindList
	// The list is only read.
	if err := p.Reader.List(ctx, &treebinds, client.UnsafeDisableDeepCopy); err != nil {
		return err
	}
	asked := demand(treebinds.Items)
	groups := map[paceGroup]groupFloor{}
	// over is the hosts that are asked more than their budget. What is counted for them now is all there is to say of them.
	over := map[string]bool{}
	for group, computed := range floorsFrom(asked, p.Budget, 1) {
		groups[group] = groupFloor{computed: computed, published: publishedFloor(p.groups[group].published, computed)}
		over[group.host] = true
	}
	// A host that had floors and is within its budget again, but still asked more than nine tenths of it, keeps floors, so
	// that a Treebind that comes and goes at the edge of the budget does not turn the floor of every other one on and off.
	// They are counted anew against those nine tenths, and are never longer than what was told, so that they fall with the
	// demand.
	kept := floorsFrom(asked, p.Budget, crowdedAt)
	for group, had := range p.groups {
		if computed, stays := kept[group]; stays && !over[group.host] {
			groups[group] = groupFloor{computed: computed, published: min(had.published, publishedFloor(had.published, computed))}
		}
	}
	p.groups, p.counted = groups, p.clock()
	return nil
}

func (p *Pacer) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}
