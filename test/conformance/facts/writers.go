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

package facts

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// What the checks of failure and the writer lock decide about who writes: the slots of the writer lock that a pod which mounts the
// claim reads (docs/adr/0012), the line of the log of an agent that says it took the lock, and the sync pods that the API lists.

// Slot is a slot of the writer lock: the number in the name of its file, and what its record says. A record is written after its
// slot is made, so a slot can be read before it has one, and then it has no holder.
type Slot struct {
	Number   uint64
	Holder   string
	Epoch    uint64
	Released bool
}

// SlotsScript is the shell that lists the slots of the lock directory, one a line: the number of the slot, a space and its record.
// A slot that the holder removes while it is listed is left out, as is the pattern itself in a directory with no slot, which cat
// does not find either. A directory that cannot be entered fails it, with what the shell said, as one that a pod of root cannot
// read on a server that maps root to another user.
func SlotsScript(dir string) string {
	return "cd " + dir + ` && for f in slot-*; do r="$(cat "$f" 2>/dev/null)" || continue; echo "${f#slot-} $r"; done`
}

// ParseSlots reads what SlotsScript printed. A record that is not one that the agent writes, empty or torn, is a slot of a holder
// that is not known, as it is to the agents (docs/adr/0012).
func ParseSlots(output string) ([]Slot, error) {
	var slots []Slot
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		number, record, _ := strings.Cut(line, " ")
		n, err := strconv.ParseUint(number, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the line %q is not a slot of the writer lock", line)
		}
		slot := Slot{Number: n}
		var fields struct {
			Epoch    uint64 `json:"epoch"`
			Holder   string `json:"holder"`
			Released bool   `json:"released"`
		}
		if json.Unmarshal([]byte(record), &fields) == nil {
			slot.Holder, slot.Epoch, slot.Released = fields.Holder, fields.Epoch, fields.Released
		}
		slots = append(slots, slot)
	}
	return slots, nil
}

// LockSeen gathers the slots of the writer lock from every listing that a check takes. A holder removes its older slots, so what
// one listing shows of a holder the next may not: what was seen once counts.
type LockSeen struct {
	slots map[uint64]Slot
}

// Add takes the slots of one listing. A slot that was read before its record was written is replaced by the one that has it.
func (l *LockSeen) Add(slots []Slot) {
	if l.slots == nil {
		l.slots = map[uint64]Slot{}
	}
	for _, slot := range slots {
		if before, ok := l.slots[slot.Number]; !ok || before.Holder == "" {
			l.slots[slot.Number] = slot
		}
	}
}

// Slots are the slots seen, in the order of their numbers.
func (l *LockSeen) Slots() []Slot {
	return slices.SortedFunc(maps.Values(l.slots), func(a, b Slot) int {
		switch {
		case a.Number < b.Number:
			return -1
		case a.Number > b.Number:
			return 1
		}
		return 0
	})
}

// Holders are the holders that made a slot that was seen, in the order of their epochs.
func (l *LockSeen) Holders() []string {
	epochs := l.epochs()
	return slices.SortedFunc(maps.Keys(epochs), func(a, b string) int {
		if epochs[a] != epochs[b] {
			if epochs[a] < epochs[b] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
}

// HoldersFrom are the holders that made a slot numbered from the epoch on, in the order of their epochs: the holders since a tenure
// began. A slot below it is of the holders before, which the holder removes only at its first heartbeat.
func (l *LockSeen) HoldersFrom(epoch uint64) []string {
	var since LockSeen
	for _, slot := range l.slots {
		if slot.Number >= epoch {
			since.Add([]Slot{slot})
		}
	}
	return since.Holders()
}

// epochs is the epoch of each holder, the lowest that its records give.
func (l *LockSeen) epochs() map[string]uint64 {
	epochs := map[string]uint64{}
	for _, slot := range l.slots {
		if slot.Holder == "" {
			continue
		}
		if epoch, ok := epochs[slot.Holder]; !ok || slot.Epoch < epoch {
			epochs[slot.Holder] = slot.Epoch
		}
	}
	return epochs
}

// TwoHolders says where the slots seen show two agents that held the lock at once, and nothing when they show one at a time. A
// holder keeps the lock by making the next slot, and its tenure begins with the slot of its epoch (docs/adr/0012). So a holder that
// made a slot, a heartbeat or a release, above the epoch of a holder that came after it went on as if it held the lock after the
// other had taken it. A holder whose records give two epochs took the lock twice in one start of its agent, which an agent never
// does: it stops when it loses the lock. Seeing no slot is a problem too: nothing then shows who held the lock.
func (l *LockSeen) TwoHolders() []string {
	if len(l.slots) == 0 {
		return []string{"no slot of the writer lock was seen"}
	}
	var problems []string
	epochs := l.epochs()
	holders := l.Holders()
	for _, slot := range l.Slots() {
		if slot.Holder == "" {
			continue
		}
		if slot.Epoch != epochs[slot.Holder] {
			problems = append(problems, fmt.Sprintf("the holder %s wrote the epochs %d and %d", slot.Holder, epochs[slot.Holder],
				slot.Epoch))
		}
		for _, later := range holders {
			if epoch := epochs[later]; epoch > epochs[slot.Holder] && slot.Number > epoch {
				problems = append(problems, fmt.Sprintf("the holder %s made the slot %d after %s took the lock at the epoch %d: "+
					"two agents held it at once", slot.Holder, slot.Number, later, epoch))
			}
		}
	}
	return named(problems)
}

// HolderOf says whether a holder of the writer lock is an agent of the pod: the agent names itself with the name of its pod and a
// token (internal/agent/app).
func HolderOf(holder, pod string) bool {
	token, found := strings.CutPrefix(holder, pod+"-")
	return found && token != "" && !strings.Contains(token, "-")
}

// lockTakenLine is the line in which an agent says that it took the writer lock (internal/agent/app), with its holder and its
// epoch.
var lockTakenLine = regexp.MustCompile(`(?m)^time=\S+ level=INFO msg="writer lock" check=Lock outcome=Passed .*` +
	`holds the writer lock of the volume as (\S+), from epoch (\d+)`)

// LockTaken is the holder and the epoch of the last line of the log of an agent that says that it took the writer lock. ok is false
// when the log has no such line: the agent has not taken it.
func LockTaken(log string) (holder string, epoch uint64, ok bool) {
	matches := lockTakenLine.FindAllStringSubmatch(log, -1)
	if len(matches) == 0 {
		return "", 0, false
	}
	last := matches[len(matches)-1]
	epoch, err := strconv.ParseUint(last[2], 10, 64)
	if err != nil {
		return "", 0, false
	}
	return last[1], epoch, true
}

// stepLine is a line of the log of an agent that says that it took the writer lock, or that it did a step that only the holder of
// the lock does: the checkout, a pull, a scan, a commit, a push, a resolved conflict.
var stepLine = regexp.MustCompile(`(?m)^.*(msg="writer lock" check=Lock outcome=Passed|` +
	` check=(Checkout|Pull|Changes|Commit|Push|Conflict) ).*$`)

// StepsTaken are the lines of the log of an agent that say that it took the writer lock or did a step that only its holder does. An
// agent that waits for the lock has none.
func StepsTaken(log string) []string {
	return stepLine.FindAllString(log, -1)
}

// Pod is a sync pod as one listing of the API shows it.
type Pod struct {
	UID   string
	Ready bool
}

// PodsFormat is the jsonpath of the listing of the sync pods that ParsePods reads: the uid of each pod and whether its agent is ready.
const PodsFormat = `{range .items[*]}{.metadata.uid}{"|"}{.status.containerStatuses[?(@.name=="agent")].ready}{"\n"}{end}`

// ParsePods reads a listing of the sync pods with PodsFormat.
func ParsePods(output string) ([]Pod, error) {
	var pods []Pod
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		uid, ready, found := strings.Cut(line, "|")
		if !found || uid == "" {
			return nil, fmt.Errorf("the line %q is not a pod", line)
		}
		pods = append(pods, Pod{UID: uid, Ready: ready == "true"})
	}
	return pods, nil
}

// ReadyTogether says in which listings two sync pods were ready at once, and nothing when there was never more than one: once for
// each run of listings, one after the other, in which the same pods were. No listing is a problem too: nothing then shows how many
// there were.
func ReadyTogether(listings [][]Pod) []string {
	if len(listings) == 0 {
		return []string{"the sync pods were not listed"}
	}
	var problems []string
	together, from := "", 0 // the pods ready at once in the listings from the one at from on; "" when there were not two
	end := func(to int) {
		if together == "" {
			return
		}
		where := fmt.Sprintf("in the listing %d of %d", from+1, len(listings))
		if to > from {
			where = fmt.Sprintf("in the listings %d to %d of %d", from+1, to+1, len(listings))
		}
		problems = append(problems, "the sync pods "+together+" were ready at once, "+where)
	}
	for i, pods := range listings {
		var ready []string
		for _, pod := range pods {
			if pod.Ready {
				ready = append(ready, pod.UID)
			}
		}
		now := ""
		if len(ready) > 1 {
			now = strings.Join(ready, " and ")
		}
		if now != together {
			end(i - 1)
			together, from = now, i
		}
	}
	end(len(listings) - 1)
	return named(problems)
}

// volumeCheckedLine is the line in which an agent says that the probe of the volume passed, the last of its checks of the volume
// (internal/agent/preflight). An agent that has passed them takes the writer lock next, or waits for it.
var volumeCheckedLine = regexp.MustCompile(`(?m)^time=\S+ level=INFO msg="volume check" check=POSIX outcome=Passed `)

// VolumeChecked says whether the log of an agent says that it passed its checks of the volume.
func VolumeChecked(log string) bool { return volumeCheckedLine.MatchString(log) }

// NotBackInSync is the reason of a check that did not run because an earlier check failed and the Treebind did not come back in
// sync after it, so that the check could not begin where it has to.
func NotBackInSync(check string) string {
	return check + " failed, and the Treebind did not come back in sync after it"
}

// volumeProbeLine is the line in which an agent says what it measured of the volume, once its checks of it have passed
// (internal/agent/app). The answers are taken as the agent wrote them.
var volumeProbeLine = regexp.MustCompile(`(?m)^time=\S+ level=INFO msg="volume probe" ` +
	`(symlinks=\S+ executableBit=\S+ case=\S+ ownEvents=\S+ otherClientsEvents=\S+)$`)

// VolumeProbe is what the log of an agent says it measured of its volume, at its last start, and false when it has no line of it.
func VolumeProbe(log string) (string, bool) {
	lines := volumeProbeLine.FindAllStringSubmatch(log, -1)
	if len(lines) == 0 {
		return "", false
	}
	return lines[len(lines)-1][1], true
}
