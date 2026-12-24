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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// version is what somebody made of an object.
type version struct {
	id string
	// value is empty when the object was removed.
	value string
	// over says that nobody waits for it any more: a person who saw it changed the object again, or an accident took it that no bridge can see.
	over bool
}

// history is people, an agent, a bridge and accidents that act on one volume and one application, in an order that a number decides. It knows who made
// which version from which, so it can say whether a change of a person is lost.
type history struct {
	*world
	random *rand.Rand
	o      Options
	// calm has one person act at a time, and no accidents. Then there is never a conflict.
	calm     bool
	versions []version
	// app, draft and file are the versions that the sides have, by ID. Version 0 is that of an object that no person removed and that is not there.
	app, draft, file map[string]int
	// inApp and inFile are all versions that a side had, in order.
	inApp, inFile map[string][]int
	// common has the values that the bridge can know as those that both sides last had. To go back to one of them is no change.
	common map[string][]string
	// listed has the values that the application gave a pass that is under way.
	listed map[string]string
	// taking has the sides that a person took of some objects, in a pass that they asked for.
	taking map[string]Winner
	// unwanted has the objects of which a person took the side that does not have them, and may never have had.
	unwanted map[string]bool
	// touched has the objects that somebody changed during the pass. unsure has those that the bridge wrote where nothing tells it, once it was cut
	// off, that it did, with what it goes on from then: what was common before, and at the end what was there. calling has what a call was
	// about to give the application, until the ledger says what became of it.
	touched map[string]bool
	unsure  map[string][]string
	calling []Change
	// pull is what a pull is about to write, begun since the number of passes in age, and torn is what is in a file that it has half written.
	pull map[string]int
	torn map[string]string
	age  int
	// passes counts them, and since is the number of versions at the start of the last. tornIn is the pass in which a file was last there in part (see
	// inPart).
	passes int
	since  int
	tornIn map[string]int
	// forgets says that no text is remembered from one look to the next, so that something can happen at each of them.
	forgets bool
	// free says that the agent does not wait for an answer, so that its loop goes on. inPass is set during a pass.
	free, inPass bool
	// volatile has the files that the bridge wrote and that a loss of power can still take back, with what they were, and durable is the ledger that
	// it cannot.
	volatile map[string]string
	durable  []byte
	// spoilt has the objects of which a part can come into Git, because the ledger was lost that knew it as one.
	spoilt map[string]bool
	// empty says that a side lost everything, and that no pass has looked since. Until then only objects that neither side had come to it: with one of
	// the others there it would not look as if all were lost.
	empty bool
	mute  bool
	// quiet says that nothing happens while the bridge brings an object into its form, so that some passes go by with nobody at work.
	quiet bool
	// full has the disk fail now and then. unwritten says that it did so for the last ledger: the bridge knows more then than its ledger does.
	full, unwritten bool
	writes          int
	log             []string
}

const firstObjects = 4

func newHistory(t *testing.T, seed uint64, calm bool) *history {
	h := &history{
		random: rand.New(rand.NewPCG(seed, 97)), calm: calm, versions: make([]version, 1),
		app: map[string]int{}, draft: map[string]int{}, file: map[string]int{}, inApp: map[string][]int{}, inFile: map[string][]int{},
		common: map[string][]string{}, touched: map[string]bool{}, unsure: map[string][]string{}, pull: map[string]int{}, torn: map[string]string{}, tornIn: map[string]int{}, volatile: map[string]string{}, spoilt: map[string]bool{}, unwanted: map[string]bool{},
	}
	h.o = Options{RemoveObjects: calm || h.oneIn(2), MaxRemovals: 10}
	if !calm {
		h.o.MaxRemovals = []int{1, 2, 10}[h.random.IntN(3)]
		h.o.OnConflict = []Winner{Nobody, Nobody, Nobody, Nobody, GitWins, AppWins}[h.random.IntN(6)]
	}
	h.world = newWorld(t, h.o)
	if h.oneIn(3) {
		h.world.app.form = own("x")
	}
	h.world.app.drafting, h.full, h.quiet = h.oneIn(2), !calm && h.oneIn(4), h.oneIn(2)
	h.forgets = h.oneIn(2)
	h.toDisk = h.disk
	h.start()
	for i := range firstObjects {
		id := fmt.Sprint("w", i)
		h.app[id] = 0
		h.putFile(id, h.made(id, fmt.Sprint("first ", i)))
	}
	h.say("%+v, a form of its own: %t", h.o, h.world.app.form != nil)
	h.settle()
	return h
}

func (h *history) say(format string, a ...any) { h.log = append(h.log, fmt.Sprintf(format, a...)) }

func (h *history) fail(format string, a ...any) {
	h.t.Helper()
	h.t.Fatalf("%s\n%s", fmt.Sprintf(format, a...), strings.Join(h.log, "\n"))
}

func (h *history) oneIn(n int) bool { return h.random.IntN(n) == 0 }

// start is the start of a process.
func (h *history) start() {
	h.open(h.o)
	h.bridge.s.App = (*actor)(h)
	h.bridge.s.Canonical = func(id string, raw []byte) ([]byte, error) {
		if h.forgets {
			clear(h.bridge.known)
		}
		if !h.quiet {
			h.point()
		}
		return canonical(id, raw)
	}
}

// made gives the number of a new version, which a person made of those that they saw. Where two people had made the same, they saw both.
func (h *history) made(id, value string, saw ...int) int {
	for _, n := range saw {
		h.over(id, h.value(n))
	}
	h.touched[id] = true
	h.versions = append(h.versions, version{id: id, value: value, over: slices.Contains(h.common[id], value)})
	return len(h.versions) - 1
}

// had says whether one of the versions has the value.
func (h *history) had(versions []int, value string) bool {
	return slices.ContainsFunc(versions, func(n int) bool { return h.value(n) == value })
}

func (h *history) value(n int) string { return h.versions[n].value }

// over says of all that made an object so that nobody waits for it any more.
func (h *history) over(id, value string) {
	for i, v := range h.versions {
		if v.id == id && v.value == value {
			h.versions[i].over = true
		}
	}
}

// parsed gives the value of an object, and whether it is only a part of one.
func (h *history) parsed(content string) (value string, part bool) {
	if content == "" {
		return "", false
	}
	var v struct {
		V string `json:"v"`
		Z string `json:"z"`
	}
	if err := json.Unmarshal([]byte(content), &v); err != nil {
		h.fail("%q is no object: %v", content, err)
	}
	return v.V, v.Z != ""
}

// whole says whether the application has all of a version, and not only what a call left of it.
func (h *history) whole(id, value string) bool {
	_, part := h.parsed(h.world.app.objects[id])
	return h.value(h.app[id]) == value && !part
}

// putApp and putFile are the work of a person in the application, and of a pull.
func (h *history) putApp(id string, n int) {
	delete(h.world.app.objects, id)
	delete(h.world.app.edited, id)
	delete(h.world.app.leftover, id)
	delete(h.draft, id)
	h.world.app.saved[id]++
	if value := h.value(n); value != "" {
		content := body(value)
		if h.world.app.form != nil {
			content = h.world.app.form(content)
		}
		h.world.app.objects[id] = content
	}
	h.same(id, n, h.inApp[id], h.inFile[id])
	h.app[id] = n
	h.inApp[id] = append(h.inApp[id], n)
}

// same is for a person who makes what the other side has, or what only the other side had and they can have from nowhere else. Whoever goes on from
// that one goes on from both.
func (h *history) same(id string, n int, own, others []int) {
	value := h.value(n)
	for i, v := range h.versions {
		taken := len(others) > 0 && h.value(others[len(others)-1]) == value || h.had(others, value) && !h.had(own, value)
		if i != n && v.id == id && v.value == value && v.over && taken {
			h.versions[n].over = true
		}
	}
}

func (h *history) putFile(id string, n int) {
	content := ""
	if value := h.value(n); value != "" {
		content = body(value)
	}
	h.onDisk(id, content)
	delete(h.torn, id)
	delete(h.volatile, id)
	h.file[id] = n
	h.inFile[id] = append(h.inFile[id], n)
	h.met(id)
}

// met is for a pass that finds in the file what the application gave it: that is what both sides have for it, whatever happens a moment later.
func (h *history) met(id string) {
	value := h.value(h.file[id])
	if h.listed == nil || h.listed[id] != value {
		return
	}
	h.common[id] = append(h.common[id], value)
	if h.value(h.app[id]) != value {
		// Somebody went on from it in the application already.
		h.over(id, value)
	}
}

// onDisk writes a file as Git does: the old one is removed, and a new one is made. Each has another time, as they have when a person made them.
func (h *history) onDisk(id, content string) {
	if err := os.Remove(h.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	if content == "" {
		return
	}
	h.world.pull(id, content)
	h.writes++
	at := time.Unix(int64(h.writes), 0)
	h.must(os.Chtimes(h.path(id), at, at))
}

// latest gives the last version with the value that a side had.
func (h *history) latest(had []int, id, value string) int {
	for _, n := range slices.Backward(had) {
		if h.value(n) == value {
			return n
		}
	}
	if value == "" && h.unwanted[id] {
		return 0
	}
	h.fail("the bridge wrote %q as %s, which the other side never had", value, id)
	return 0
}

// look finds what the bridge wrote to the files.
func (h *history) look() {
	for _, id := range slices.Sorted(maps.Keys(h.file)) {
		n, content := h.file[id], h.world.file(id)
		if torn, is := h.torn[id]; is && torn == content {
			continue
		}
		value, part := h.parsed(content)
		if part && !h.spoilt[id] {
			h.fail("a part of %s came into Git", id)
		}
		if value == h.value(n) {
			continue
		}
		before, there := h.value(n), ""
		if _, is := h.torn[id]; is {
			// Only a file that was not there is written while a pull is at it.
			before = ""
		}
		if before != "" {
			there = body(before)
		}
		if _, is := h.volatile[id]; !is {
			h.volatile[id] = there
		}
		h.unsure[id] = append(slices.Clone(h.common[id]), before)
		delete(h.torn, id)
		h.file[id] = h.latest(h.inApp[id], id, value)
		h.inFile[id] = append(h.inFile[id], h.file[id])
		h.common[id] = []string{value}
		h.say("    the bridge writes the file %s: %q", id, value)
	}
}

// disk stands for the wait for the disk.
func (h *history) disk(f *os.File) error {
	if h.inPass {
		// The files were read since the application was. Nothing is given up at the second wait.
		h.givenUp()
		h.taking = nil
	}
	h.point()
	info, err := f.Stat()
	h.must(err)
	state, err := os.Stat(filepath.Dir(h.ledger()))
	h.must(err)
	if h.full && h.inPass && h.oneIn(8) {
		h.look()
		content, _ := os.ReadFile(f.Name())
		h.unwritten = h.unwritten || info.IsDir() || strings.Contains(string(content), `"version"`)
		h.say("    the disk is full for %s", filepath.Base(f.Name()))
		return errFull
	}
	switch {
	case !info.IsDir():
	case os.SameFile(info, state):
		if h.durable, err = os.ReadFile(h.ledger()); err != nil && !errors.Is(err, os.ErrNotExist) {
			h.t.Fatal(err)
		}
		clear(h.unsure)
		h.calling, h.unwritten = nil, false
	default:
		h.look()
		clear(h.volatile)
	}
	return nil
}

// actor is the application of a history, in which something else can happen during a call.
type actor history

func (a *actor) List(ctx context.Context) ([]Listed, error) {
	h := (*history)(a)
	h.point()
	l, err := h.world.app.List(ctx)
	// An application lists its objects in any order.
	h.random.Shuffle(len(l), func(i, j int) { l[i], l[j] = l[j], l[i] })
	h.listed = map[string]string{}
	for id, n := range h.app {
		h.listed[id] = h.value(n)
		h.met(id)
	}
	h.givenUp()
	h.point()
	return l, err
}

// givenUp is for what a person gives up who takes the other side: what is there when the pass looks. It is what both sides last had from then on. What
// is made after that look is not given up.
func (h *history) givenUp() {
	for id, side := range h.taking {
		n := h.file[id]
		if side == GitWins {
			n = h.app[id]
			h.over(id, h.value(h.draft[id]))
		} else if _, part := h.parsed(h.world.app.objects[id]); part {
			// The person looked at it, and wants it in Git.
			h.spoilt[id] = true
		}
		h.over(id, h.value(n))
		h.common[id] = append(h.common[id], h.value(n))
		h.unwanted[id] = true
	}
}

func (a *actor) Put(ctx context.Context, changes []Change) (map[string]Reply, error) {
	return (*history)(a).call(ctx, changes, h2put)
}

func (a *actor) Remove(ctx context.Context, changes []Change) (map[string]Reply, error) {
	return (*history)(a).call(ctx, changes, h2remove)
}

func h2put(m *memory) caller    { return m.Put }
func h2remove(m *memory) caller { return m.Remove }

// call makes a call, and finds what it wrote into the application.
func (h *history) call(ctx context.Context, changes []Change, to func(*memory) caller) (map[string]Reply, error) {
	h.calling = changes
	h.point()
	m := h.world.app
	before, saved := maps.Clone(m.objects), maps.Clone(m.saved)
	replies, err := to(m)(ctx, changes)
	for _, c := range changes {
		id := c.ID
		if _, replied := replies[id]; !replied {
			h.unheard(c)
		}
		if m.saved[id] == saved[id] {
			continue
		}
		delete(h.draft, id)
		if left, is := m.leftover[id]; is {
			h.say("    the application gets %s, and cannot publish it: %q", id, left)
			continue
		}
		value, part := h.parsed(m.objects[id])
		h.say("    the application gets %s: %q, a part: %t", id, value, part)
		if was, _ := h.parsed(before[id]); was == "" {
			// It was not there, and has no revision that would say that it was made and removed again.
			h.unsure[id] = append(slices.Clone(h.common[id]), "")
		}
		if value != h.value(h.app[id]) {
			h.app[id] = h.latest(h.inFile[id], id, value)
			h.inApp[id] = append(h.inApp[id], h.app[id])
		}
		h.common[id] = []string{value}
	}
	h.point()
	if h.mute {
		h.cutOff()
		return nil, errors.New("the driver took too long")
	}
	return replies, err
}

// unheard is for a change of which the bridge does not hear what became of it.
func (h *history) unheard(c Change) {
	value, _ := h.parsed(string(c.Body))
	h.taken(c.ID, value, h.inApp[c.ID])
}

// taken is for what the bridge was about to write to a side. When it is there at the next look the bridge takes it for its own, also when somebody made
// the same during the pass.
func (h *history) taken(id, value string, side []int) {
	h.common[id] = append(h.common[id], value)
	for n := h.since; n < len(h.versions); n++ {
		if v := h.versions[n]; v.id == id && v.value == value && slices.Contains(side, n) {
			h.versions[n].over = true
		}
	}
}

// cutOff is the end of a call, or of a pass, of which the bridge does not hear.
func (h *history) cutOff() {
	for id, values := range h.unsure {
		h.common[id] = append(h.common[id], values...)
		h.over(id, values[len(values)-1])
	}
	clear(h.unsure)
	for _, c := range h.calling {
		h.unheard(c)
		// The edit that the call left looks like the one of a person now.
		delete(h.world.app.leftover, c.ID)
	}
	h.calling = nil
}

// killed is the end of a process.
func (h *history) killed() {
	h.inPass = false
	h.look()
	h.cutOff()
	for id, value := range h.listed {
		h.taken(id, value, append(slices.Clone(h.inFile[id]), h.pull[id]))
	}
}

// point is a moment of a pass at which something else can happen.
func (h *history) point() {
	if !h.inPass || !h.oneIn(12) {
		return
	}
	h.look()
	switch n := h.random.IntN(8); {
	case n == 0 && (!h.calm || (h.world.app.form == nil && len(h.world.app.halfway) == 0)):
		h.say("    the process is killed")
		die()
	case h.calm:
	case n < 4:
		h.say("    meanwhile")
		h.personInApp()
	case h.free:
		h.say("    meanwhile")
		h.agent()
	}
}

// any gives an object, and sometimes a new one.
func (h *history) any() string {
	ids := slices.Sorted(maps.Keys(h.file))
	if len(ids) == 0 || h.oneIn(6) {
		id := fmt.Sprint("w", len(ids))
		h.app[id], h.file[id], h.common[id] = 0, 0, []string{""}
		return id
	}
	return ids[h.random.IntN(len(ids))]
}

// known says whether a side ever had the object.
func (h *history) known(id string) bool { return len(h.inApp[id])+len(h.inFile[id]) > 0 }

// change gives the value that a person gives an object: a new one, nothing, or one that it had before.
func (h *history) change(id string, now int) string {
	if h.value(now) != "" && h.oneIn(5) && (!h.calm || id != "w0") {
		return ""
	}
	if h.oneIn(3) {
		var earlier []string
		for _, v := range h.versions[1:] {
			if v.id == id && v.value != "" && v.value != h.value(now) {
				earlier = append(earlier, v.value)
			}
		}
		if len(earlier) > 0 {
			return earlier[h.random.IntN(len(earlier))]
		}
	}
	return fmt.Sprint("value ", len(h.versions))
}

func (h *history) personInApp() {
	id := h.any()
	now, draft := h.app[id], h.draft[id]
	if len(h.inApp[id]) > 0 && now == 0 || h.empty && h.known(id) {
		// The application lost it, and gives a new object an ID of its own.
		return
	}
	left, is := h.world.app.leftover[id]
	switch {
	case is && draft == 0 && h.oneIn(3):
		h.say("in the application the edit of %s that a call left is dropped", id)
		h.world.app.saved[id]++
		delete(h.world.app.edited, id)
		delete(h.world.app.leftover, id)
	case is && draft == 0 && h.oneIn(3):
		value, _ := h.parsed(left)
		h.say("in the application the edit of %s that a call left is published: %q", id, value)
		h.putApp(id, h.made(id, value, now))
	case draft != 0 && h.oneIn(2):
		h.say("in the application the edit of %s is published: %q", id, h.value(draft))
		h.putApp(id, draft)
	case h.value(now) != "" && !h.calm && h.oneIn(5):
		h.draft[id] = h.made(id, fmt.Sprint("value ", len(h.versions)), now, draft)
		h.world.app.edited[id] = true
		h.world.app.saved[id]++
		delete(h.world.app.leftover, id)
		h.say("in the application %s is edited, and not published: %q", id, h.value(h.draft[id]))
	default:
		value := h.change(id, now)
		h.say("in the application %s becomes %q", id, value)
		h.putApp(id, h.made(id, value, now, draft))
	}
}

// agent goes on with a pull that has begun, or begins one. People change files in Git from what the agent has committed.
func (h *history) agent() {
	if len(h.pull) > 0 {
		h.goOn()
		return
	}
	h.age = 0
	for range 1 + h.random.IntN(2) {
		id := h.any()
		if _, twice := h.pull[id]; twice || h.empty && h.known(id) {
			continue
		}
		clear(h.volatile)
		value := h.change(id, h.file[id])
		// Whoever writes a file that was removed by mistake knows from Git what it was.
		saw := slices.DeleteFunc(slices.Clone(h.inFile[id]), func(n int) bool { return n == 0 })
		h.pull[id] = h.made(id, value, append(saw[max(0, len(saw)-1):], h.file[id])...)
		h.same(id, h.pull[id], h.inFile[id], h.inApp[id])
		h.say("in Git %s becomes %q, and a pull begins", id, value)
	}
	if !h.oneIn(3) {
		h.goOn()
	}
}

// inPart says whether a pass may find a file as a pull has it for a moment: gone, or half written. Not when the pass before found the same, because
// a pull did that to it as well, or because the file was not there and came since. Two such moments in a row are not to be expected, and nothing
// would tell them from a file that rests.
func (h *history) inPart(id, content string) bool {
	last, torn := h.tornIn[id]
	came := content == "" && h.value(h.file[id]) != "" && h.bridge.before != nil && h.bridge.before[id] == ""
	return (!torn || h.passes > last+1) && !came
}

// goOn writes the files of the pull, or leaves one of them half written.
func (h *history) goOn() {
	for _, id := range slices.Sorted(maps.Keys(h.pull)) {
		if content := []string{"", `{"v":"val`}[h.random.IntN(2)]; h.age == 0 && h.oneIn(4) && h.inPart(id, content) {
			h.tornIn[id], h.torn[id] = h.passes, content
			h.onDisk(id, content)
			h.say("    the pull has written a part of %s: %q", id, h.torn[id])
			return
		}
		h.say("    the pull writes %s: %q", id, h.value(h.pull[id]))
		if was := h.value(h.file[id]); slices.Contains(h.common[id], was) {
			// For the bridge both sides had this one, and Git goes on from it, whoever made it in the application meanwhile.
			h.over(id, was)
		}
		h.putFile(id, h.pull[id])
		delete(h.pull, id)
	}
}

// accident is what a bridge cannot tell from the work of a person.
func (h *history) accident() {
	switch h.random.IntN(4) {
	case 0:
		h.say("the application loses all its objects")
		h.empty = true
		for id, n := range h.app {
			if h.value(n) != "" {
				// What a pull is about to write over is not in Git yet either, nor is a file that a loss of power can still take back.
				_, pulled := h.pull[id]
				if _, unsafe := h.volatile[id]; pulled || unsafe || h.value(h.file[id]) != h.value(n) {
					h.over(id, h.value(n))
				}
				h.over(id, h.value(h.draft[id]))
				h.putApp(id, 0)
			}
		}
	case 1:
		if len(h.pull) > 0 {
			return
		}
		h.say("in Git all files are removed by mistake")
		h.empty = true
		for id, n := range h.file {
			if h.value(n) != "" {
				if !h.whole(id, h.value(n)) {
					h.over(id, h.value(n))
				}
				h.putFile(id, 0)
			}
		}
	case 2:
		if h.unwritten {
			// The bridge goes on from what it knows.
			return
		}
		h.say("the ledger is lost")
		clear(h.world.app.leftover)
		h.must(os.WriteFile(h.ledger(), nil, 0o600))
		h.durable = nil
		for id, content := range h.world.app.objects {
			if _, part := h.parsed(content); part {
				h.spoilt[id] = true
			}
		}
		// What was removed on one side comes back from the other, until the bridge has seen the object on both again.
		for i, v := range h.versions {
			if v.value == "" {
				h.versions[i].over = true
			}
		}
		for id := range h.file {
			h.common[id] = []string{""}
		}
	default:
		if h.oneIn(2) {
			h.o.RemoveObjects, h.o.MaxRemovals = h.oneIn(2), []int{1, 2, 10}[h.random.IntN(3)]
			h.o.OnConflict = []Winner{Nobody, Nobody, GitWins, AppWins}[h.random.IntN(4)]
		}
		h.say("the bridge starts again, %+v", h.o)
		if h.unwritten {
			h.cutOff()
			h.unwritten = false
		}
		h.start()
	}
}

// trouble is what goes wrong in the application during one pass.
func (h *history) trouble() {
	m := h.world.app
	for _, id := range slices.Sorted(maps.Keys(h.file)) {
		if h.oneIn(12) {
			what := []map[string]error{m.refused, m.halfway}[h.random.IntN(2)]
			what[id] = errors.New(noCredential)
		}
		if h.oneIn(20) {
			m.silent[id] = true
		}
	}
	if h.oneIn(20) {
		m.listing = errors.New("it is down")
	}
	if h.oneIn(20) {
		m.putting, m.removing = errors.New("the driver does not start"), errors.New("the driver does not start")
	}
	h.mute = h.oneIn(10) && (!h.calm || (m.form == nil && len(m.halfway) == 0))
	h.say("  refused %v, halfway %v, silent %v, down %v, no driver %v, no reply %t", slices.Sorted(maps.Keys(m.refused)),
		slices.Sorted(maps.Keys(m.halfway)), slices.Sorted(maps.Keys(m.silent)), m.listing, m.putting, h.mute)
}

func (h *history) noTrouble() {
	m := h.world.app
	clear(m.refused)
	clear(m.halfway)
	clear(m.silent)
	m.listing, m.putting, m.removing, h.mute = nil, nil, nil, false
}

// aPass makes a pass of any kind, in which other things can happen.
func (h *history) aPass() {
	if h.age > 0 {
		// A pull is taken to be over within the time between two passes.
		h.goOn()
	}
	h.free = true
	var whole func() bool
	kind := "on the timer"
	h.taking = nil
	take := map[string]Winner{}
	person := !h.calm && h.oneIn(6)
	switch {
	case person:
		for range h.random.IntN(4) {
			take[h.any()] = []Winner{GitWins, AppWins}[h.random.IntN(2)]
		}
		h.taking = maps.Clone(take)
		kind = fmt.Sprintf("for a person, who takes %v", take)
	case h.oneIn(2):
		h.free = len(h.pull) > 0
		waits := !h.free
		kind = fmt.Sprintf("for the agent, which waits: %t", waits)
		whole = func() bool {
			// It can give up at any time from here on.
			h.free = true
			return waits
		}
	}
	h.say("a pass %s", kind)
	h.passes, h.since = h.passes+1, len(h.versions)
	h.trouble()
	h.inPass = true
	clear(h.touched)
	if !h.unwritten {
		clear(h.unsure)
	}
	h.run(func(ctx context.Context) (Result, error) {
		if person {
			return h.bridge.PassForPerson(ctx, take)
		}
		return h.bridge.Pass(ctx, whole)
	})
	h.inPass, h.listed, h.taking = false, nil, nil
	h.noTrouble()
	if len(h.pull) > 0 {
		h.age++
	}
}

// run makes a pass and looks at what it did, and starts the next process when it was killed.
func (h *history) run(pass func(context.Context) (Result, error)) (r Result) {
	defer func() {
		switch end := recover().(type) {
		case nil:
		case death:
			h.killed()
			if h.oneIn(2) {
				h.powerLoss()
			}
			h.start()
			h.learned(r, true)
			h.check(r, true)
		default:
			panic(end)
		}
	}()
	r, err := pass(h.t.Context())
	h.look()
	for _, o := range r.Outcomes {
		h.say("  %s %s: %s (%v)", o.Do, o.ID, o.Why, o.Err)
	}
	if err != nil {
		h.say("  the pass ends with %v", err)
	} else {
		h.learned(r, false)
		h.empty = false
	}
	h.check(r, false)
	return r
}

// learned puts down what both sides have after a pass as what the bridge knows. It may not know it when the pass was killed, or when somebody
// changed the object meanwhile. Nor does it when the application has the object in a form of its own and the ledger was lost: that is a conflict.
func (h *history) learned(r Result, killed bool) {
	for _, o := range r.Outcomes {
		if _, left := h.world.app.leftover[o.ID]; left && o.Why == UnpublishedEdit && o.Err == nil {
			h.fail("the edit of %s that a call left is taken for the one of a person", o.ID)
		}
	}
	for id, n := range h.file {
		value := h.value(n)
		open := slices.ContainsFunc(r.Outcomes, func(o Outcome) bool {
			return o.ID == id && (o.Err != nil || slices.Contains([]Do{Conflict, Wait, Keep, Hold}, o.Do))
		})
		switch {
		case h.value(h.app[id]) != value || open:
		case h.touched[id] || killed:
			h.common[id] = append(h.common[id], value)
		default:
			h.common[id] = []string{value}
		}
	}
}

// powerLoss takes back some of what was not on the disk.
func (h *history) powerLoss() {
	for _, id := range slices.Sorted(maps.Keys(h.volatile)) {
		if h.oneIn(2) {
			continue
		}
		h.say("    the file %s is as before the bridge wrote it: %q", id, h.volatile[id])
		value, _ := h.parsed(h.volatile[id])
		h.onDisk(id, h.volatile[id])
		h.file[id] = h.latest(append([]int{0}, h.inFile[id]...), id, value)
		h.common[id] = append(h.common[id], value)
		for i, v := range h.versions[h.since:] {
			// Whoever went back during the pass to what was common before it made no change, now that the pass wrote nothing.
			if v.id == id && slices.Contains(h.common[id], v.value) {
				h.versions[h.since+i].over = true
			}
		}
	}
	clear(h.volatile)
	if h.oneIn(2) && h.durable != nil {
		h.say("    the ledger is as it last was on the disk")
		h.must(os.WriteFile(h.ledger(), h.durable, 0o600))
	}
}

// check says which change of a person is on no side, and was not reported when it went.
func (h *history) check(r Result, killed bool) {
	for n, v := range h.versions {
		if n == 0 || v.over {
			continue
		}
		pull, pulled := h.pull[v.id]
		if h.whole(v.id, v.value) || h.value(h.file[v.id]) == v.value || (pulled && h.value(pull) == v.value) || h.draft[v.id] == n {
			continue
		}
		reported := killed || slices.ContainsFunc(r.Outcomes, func(o Outcome) bool { return o.ID == v.id && o.Why != "" })
		if h.o.OnConflict != Nobody && reported {
			h.versions[n].over = true
			continue
		}
		h.fail("version %d of %s, %q, is lost", n, v.id, v.value)
	}
}

// settle lets the pull and three passes come to their end, and then looks whether every difference that is left is reported.
func (h *history) settle() {
	for len(h.pull) > 0 {
		h.age = 1
		h.goOn()
	}
	h.say("everything comes to rest")
	var r Result
	clear(h.touched)
	for range 3 {
		r = h.run(func(ctx context.Context) (Result, error) { return h.bridge.Pass(ctx, yes) })
	}
	for _, id := range slices.Sorted(maps.Keys(h.file)) {
		app, part := h.parsed(h.world.app.objects[id])
		file, same := h.parsed(h.world.file(id))
		i := slices.IndexFunc(r.Outcomes, func(o Outcome) bool { return o.ID == id })
		if _, left := h.world.app.leftover[id]; left && i < 0 {
			h.fail("the application still has an edit of %s that a call left, and nothing says so", id)
		}
		if app == file && part == same {
			// With no ledger the bridge cannot know that a form of the application's own is the same object.
			if i >= 0 && (h.calm || h.world.app.form == nil) {
				h.fail("both sides have %s, and the last pass did %+v", id, r.Outcomes[i])
			}
			continue
		}
		if i < 0 {
			h.fail("%s is %q in the application (a part: %t) and %q in Git, and nothing says so", id, app, part, file)
		}
		if o := r.Outcomes[i]; o.Err != nil || o.Why == "" || !slices.Contains([]Do{Conflict, Keep, Hold}, o.Do) || (r.Answer() == nil) != (o.Do == Keep) && o.Do != Keep {
			h.fail("%s is not at rest: %+v", id, o)
		}
		if h.calm {
			h.fail("%s is %q in the application and %q in Git, and only one person made changes: %+v", id, app, file, r.Outcomes[i])
		}
	}
}

func FuzzNoChangeIsLost(f *testing.F) {
	for seed := range uint64(100) {
		f.Add(seed)
	}
	f.Fuzz(noChangeIsLost)
}

func noChangeIsLost(t *testing.T, seed uint64) {
	h := newHistory(t, seed, false)
	for range 30 {
		switch n := h.random.IntN(20); {
		case n < 5:
			h.personInApp()
		case n < 9:
			h.agent()
		case n == 9:
			h.accident()
		default:
			h.aPass()
		}
	}
	h.settle()
}

func FuzzOnePersonAtATimeHasNoConflict(f *testing.F) {
	for seed := range uint64(50) {
		f.Add(seed)
	}
	f.Fuzz(onePersonAtATimeHasNoConflict)
}

func onePersonAtATimeHasNoConflict(t *testing.T, seed uint64) {
	h := newHistory(t, seed, true)
	for range 10 {
		if h.oneIn(2) {
			h.personInApp()
		} else {
			h.agent()
		}
		for range h.random.IntN(4) {
			h.aPass()
			if h.oneIn(4) {
				h.start()
			}
		}
		h.settle()
	}
}
