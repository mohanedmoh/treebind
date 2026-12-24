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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// memory is an application that keeps its objects in memory. A test that has a loop running looks at it through with.
type memory struct {
	mu      sync.Mutex
	objects map[string]string
	edited  map[string]bool
	// saved counts how often an object was written, where that is to be seen in its revision.
	saved map[string]int
	// listing, putting and removing are the errors of a whole call.
	listing, putting, removing error
	// refused is the error of an object of which nothing is written, and halfway the one that comes after it was written, as of a workflow
	// that is saved and then not published.
	refused, halfway map[string]error
	// drafting has the application save an object as an edit first and publish it then, as n8n does. What a call leaves halfway is an edit then,
	// beside the version from before, and leftover has it.
	drafting bool
	leftover map[string]string
	// silent has the objects that a reply leaves out, and unlisted those that the list leaves out.
	silent, unlisted map[string]bool
	// form is what the application makes of an object that is put into it.
	form func(string) string
	// calls says what was asked of the application, in order.
	calls []string
}

func newMemory() *memory {
	return &memory{
		objects: map[string]string{}, edited: map[string]bool{}, saved: map[string]int{}, refused: map[string]error{}, halfway: map[string]error{},
		silent: map[string]bool{}, unlisted: map[string]bool{}, leftover: map[string]string{},
	}
}

func (m *memory) with(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

// revision is another one for every state of the object, and empty when it is not there.
func (m *memory) revision(id string) string {
	body, there := m.objects[id]
	if !there {
		return ""
	}
	return fmt.Sprintf("r%d %s, an edit: %t", m.saved[id], body, m.edited[id])
}

func (m *memory) listed(id string) Listed {
	return Listed{ID: id, Body: []byte(m.objects[id]), Revision: m.revision(id), Edited: m.edited[id]}
}

func (m *memory) List(context.Context) ([]Listed, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Listed, 0, len(m.objects))
	for _, id := range slices.Sorted(maps.Keys(m.objects)) {
		if !m.unlisted[id] {
			out = append(out, m.listed(id))
		}
	}
	return out, m.listing
}

// takes says why a change is not taken at all.
func (m *memory) takes(c Change) error {
	if c.Revision != m.revision(c.ID) {
		return errors.New("the object is at another revision")
	}
	return m.refused[c.ID]
}

// half is what the application has of an object that it took halfway.
func half(content string) string { return strings.Replace(content, "}", `,"z":"half"}`, 1) }

func (m *memory) Put(_ context.Context, changes []Change) (map[string]Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	replies := map[string]Reply{}
	ids := make([]string, 0, len(changes))
	for _, c := range changes {
		ids = append(ids, c.ID)
		if m.putting != nil || m.silent[c.ID] {
			continue
		}
		if err := m.takes(c); err != nil {
			replies[c.ID] = Reply{Err: err}
			continue
		}
		content, err := string(c.Body), m.halfway[c.ID]
		if _, there := m.objects[c.ID]; err != nil && m.drafting && there {
			m.saved[c.ID]++
			m.edited[c.ID], m.leftover[c.ID] = true, content
			now := m.listed(c.ID)
			replies[c.ID] = Reply{Now: &now, Err: err}
			continue
		}
		delete(m.leftover, c.ID)
		if m.form != nil {
			content = m.form(content)
		}
		if err != nil {
			content = half(content)
		}
		m.objects[c.ID] = content
		m.saved[c.ID]++
		delete(m.edited, c.ID)
		now := m.listed(c.ID)
		replies[c.ID] = Reply{Now: &now, Err: err}
	}
	m.calls = append(m.calls, "put "+strings.Join(ids, " "))
	return replies, m.putting
}

func (m *memory) Remove(_ context.Context, changes []Change) (map[string]Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	replies := map[string]Reply{}
	for _, c := range changes {
		m.calls = append(m.calls, "remove "+c.ID)
		if m.removing != nil || m.silent[c.ID] {
			continue
		}
		if err := m.takes(c); err != nil {
			replies[c.ID] = Reply{Err: err}
			continue
		}
		m.saved[c.ID]++
		if err := m.halfway[c.ID]; err != nil {
			m.objects[c.ID] = half(m.objects[c.ID])
			now := m.listed(c.ID)
			replies[c.ID] = Reply{Now: &now, Err: err}
			continue
		}
		delete(m.objects, c.ID)
		delete(m.edited, c.ID)
		delete(m.leftover, c.ID)
		replies[c.ID] = Reply{}
	}
	return replies, m.removing
}

// canonical is a form for the tests: JSON with its keys in order.
func canonical(_ string, raw []byte) ([]byte, error) {
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	out, err := json.Marshal(v)
	return append(out, '\n'), err
}

// asLine is a form that costs little, for the tests with objects of many MiB: what was given, with a line end.
func asLine(_ string, raw []byte) ([]byte, error) {
	return append(bytes.TrimSuffix(raw, []byte("\n")), '\n'), nil
}

// noObject is what neither side can use.
const noObject = "{half"

// body is an object with a value, in the canonical form.
func body(value string) string { return fmt.Sprintf("{\"v\":%q}\n", value) }

// world is an application, a directory and a bridge between them.
type world struct {
	t      *testing.T
	root   string
	app    *memory
	bridge *Bridge
	// toDisk is how a bridge that is opened waits for the disk.
	toDisk func(*os.File) error
}

const (
	syncedDir = "workflows"
	stateDir  = "state"
)

func newWorld(t *testing.T, o Options) *world {
	t.Helper()
	w := &world{t: t, root: t.TempDir(), app: newMemory(), toDisk: toDisk}
	w.must(os.Mkdir(filepath.Join(w.root, syncedDir), 0o755))
	w.open(o)
	return w
}

// open starts a bridge, as a pod that is replaced does. The one before is closed.
func (w *world) open(o Options) {
	w.t.Helper()
	if w.bridge != nil {
		w.must(w.bridge.Close())
	}
	if o.MaxRemovals == 0 {
		o.MaxRemovals = 10
	}
	b, err := openWith(Settings{Volume: w.root, Synced: syncedDir, State: stateDir, App: w.app, Canonical: canonical, Options: o}, w.toDisk)
	w.must(err)
	w.bridge = b
	w.t.Cleanup(func() { _ = b.Close() })
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) path(id string) string { return filepath.Join(w.root, syncedDir, id+".json") }

func (w *world) ledger() string { return filepath.Join(w.root, stateDir, ledgerName) }

// pull writes a file as a pull does.
func (w *world) pull(id, content string) {
	w.t.Helper()
	w.must(os.WriteFile(w.path(id), []byte(content), 0o644))
}

func (w *world) unlink(id string) {
	w.t.Helper()
	w.must(os.Remove(w.path(id)))
}

// file gives the content of a file, or nothing when it is not there.
func (w *world) file(id string) string {
	w.t.Helper()
	data, err := os.ReadFile(w.path(id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.t.Fatal(err)
	}
	return string(data)
}

// object gives what the application has, or nothing.
func (w *world) object(id string) (content string) {
	w.app.with(func() { content = w.app.objects[id] })
	return content
}

// inStep puts the objects on both sides, with the value one, and makes the pass that learns it.
func (w *world) inStep(ids ...string) {
	w.t.Helper()
	for _, id := range ids {
		w.app.objects[id] = body("one")
		w.pull(id, body("one"))
	}
	w.called()
	w.want(w.called())
}

func yes() bool { return true }

var errFull = errors.New("the disk is full")

// fullFor is a disk with no room for a file with the content.
func fullFor(content string) func(*os.File) error {
	return func(f *os.File) error {
		if data, err := os.ReadFile(f.Name()); err == nil && string(data) == content {
			return errFull
		}
		return toDisk(f)
	}
}

// death is the panic that stands for a process that is killed.
type death struct{}

func die() { panic(death{}) }

// killed makes a pass that calls die at some point, and opens the bridge again, as the next process does.
func (w *world) killed(o Options) {
	w.t.Helper()
	func() {
		defer func() {
			switch end := recover().(type) {
			case death:
			case nil:
				w.t.Fatal("the pass came to its end")
			default:
				panic(end)
			}
		}()
		_, _ = w.bridge.Pass(w.t.Context(), yes)
	}()
	w.open(o)
}

// dieAt has the process killed when it waits for the disk for the nth time.
func (w *world) dieAt(n int) {
	w.bridge.toDisk = func(f *os.File) error {
		if n--; n == 0 {
			die()
		}
		return toDisk(f)
	}
}

// mortal is an application whose bridge is killed during a call, before the application did anything or once it did all of it.
type mortal struct {
	*memory
	before bool
}

func (m mortal) Put(ctx context.Context, changes []Change) (map[string]Reply, error) {
	if !m.before {
		_, _ = m.memory.Put(ctx, changes)
	}
	die()
	return nil, nil
}

func (m mortal) Remove(ctx context.Context, changes []Change) (map[string]Reply, error) {
	if !m.before {
		_, _ = m.memory.Remove(ctx, changes)
	}
	die()
	return nil, nil
}

// called makes a pass that the agent asked for, and timed one that it did not.
func (w *world) called() Result {
	w.t.Helper()
	r, err := w.bridge.Pass(w.t.Context(), yes)
	w.must(err)
	return r
}

func (w *world) timed() Result {
	w.t.Helper()
	r, err := w.bridge.Pass(w.t.Context(), nil)
	w.must(err)
	return r
}

// during makes a pass that the agent asked for, and does something once the files were read.
func (w *world) during(meanwhile func()) Result {
	w.t.Helper()
	r, err := w.bridge.Pass(w.t.Context(), func() bool { meanwhile(); return true })
	w.must(err)
	return r
}

// want checks what was done, as "do id", with a word of the error or of the reason after it. An error has to be named.
func (w *world) want(r Result, want ...string) {
	w.t.Helper()
	got := make([]string, 0, len(r.Outcomes))
	for _, o := range r.Outcomes {
		line := string(o.Do) + " " + o.ID
		if o.Err != nil {
			line += ": error: " + o.Err.Error()
		} else if o.Why != "" {
			line += ": " + string(o.Why)
		}
		got = append(got, line)
	}
	if len(got) != len(want) {
		w.t.Fatalf("the pass did %q, want %q", got, want)
	}
	for i := range want {
		do, word, named := strings.Cut(want[i], ": ")
		done, why, _ := strings.Cut(got[i], ": ")
		if done != do || !strings.Contains(why, word) || (!named && strings.HasPrefix(why, "error: ")) {
			w.t.Errorf("the pass did %q, want %q", got[i], want[i])
		}
	}
}

// same checks that both sides have the content.
func (w *world) same(id, content string) {
	w.t.Helper()
	if app, file := w.object(id), w.file(id); app != content || file != content {
		w.t.Errorf("%s is %q in the application and %q in the file, want %q in both", id, app, file, content)
	}
}

// answered checks what the hook is told: nothing when there is no word, and otherwise an error with each of the words.
func (w *world) answered(r Result, words ...string) {
	w.t.Helper()
	err := r.Answer()
	if err == nil {
		if len(words) > 0 {
			w.t.Errorf("the hook is told that all is well, want an answer with %q", words)
		}
		return
	}
	if len(words) == 0 {
		w.t.Errorf("the hook is answered %v, want that all is well", err)
	}
	for _, word := range words {
		if !strings.Contains(err.Error(), word) {
			w.t.Errorf("the hook is answered %v, want an answer with %q", err, word)
		}
	}
}
