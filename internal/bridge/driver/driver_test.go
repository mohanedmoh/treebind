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

package driver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/bridge"
)

// play has the test binary be the driver, and says what it does: it plays an application that is a file, or it prints something.
const play = "TREEBIND_TEST_DRIVER"

func TestMain(m *testing.M) {
	if what := os.Getenv(play); what != "" {
		verb := os.Args[len(os.Args)-1]
		if err := drive(what, verb); err != nil {
			fmt.Fprintf(os.Stderr, "it goes wrong\n\n%s", err)
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// drive is the driver.
func drive(what, verb string) error {
	how, rest, _ := strings.Cut(what, " ")
	switch how {
	case "print":
		fmt.Print(rest)
	case "fail":
		fmt.Print(rest)
		return errors.New("the connection was refused")
	case "note":
		// It writes down what it was given.
		in, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		field := map[string]string{"list": "objects"}[verb]
		fmt.Printf(`{%q:[]}`, cmp.Or(field, "results"))
		return os.WriteFile(rest, []byte(strings.Join(os.Args[1:], " ")+"\n"+string(in)), 0o600)
	case "continues":
		// It has more to do after the output that cannot be used.
		fmt.Print("<html>", strings.Repeat(" ", 1<<20))
		return os.WriteFile(rest, nil, 0o600)
	case "endless":
		for {
			if _, err := fmt.Print(strings.Repeat(" ", 1<<16)); err != nil {
				return err
			}
		}
	case "leaves":
		// What it leaves behind has its output still open.
		left := exec.Command("sleep", "30")
		left.Stdout = os.Stdout
		if err := left.Start(); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "left", left.Process.Pid)
		fmt.Print(rest)
	case "file":
		return application(rest).drive(verb)
	default:
		return fmt.Errorf("the test has no driver that does %q", how)
	}
	return nil
}

// application is one that keeps its objects in a file.
type application string

type kept struct {
	Body     json.RawMessage `json:"body"`
	Revision int             `json:"revision"`
}

func (a application) read() (map[string]kept, error) {
	data, err := os.ReadFile(string(a))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]kept{}, nil
	}
	objects := map[string]kept{}
	return objects, errors.Join(err, json.Unmarshal(data, &objects))
}

func (a application) drive(verb string) error {
	objects, err := a.read()
	if err != nil {
		return err
	}
	if verb == "list" {
		out := []string{}
		for _, id := range slices.Sorted(maps.Keys(objects)) {
			out = append(out, fmt.Sprintf(`{"id":%q,"revision":"%d","body":%s}`, id, objects[id].Revision, objects[id].Body))
		}
		fmt.Printf(`{"objects":[%s]}`, strings.Join(out, ","))
		return nil
	}
	var in struct {
		Objects []struct {
			ID, Revision string
			Body         json.RawMessage
		}
	}
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		return err
	}
	out := []string{}
	for _, o := range in.Objects {
		if verb == "remove" {
			delete(objects, o.ID)
			out = append(out, fmt.Sprintf(`{"id":%q}`, o.ID))
			continue
		}
		next := kept{Body: o.Body, Revision: objects[o.ID].Revision + 1}
		objects[o.ID] = next
		out = append(out, fmt.Sprintf(`{"id":%q,"now":{"revision":"%d","body":%s}}`, o.ID, next.Revision, next.Body))
	}
	data, err := json.Marshal(objects)
	if err == nil {
		err = os.WriteFile(string(a), data, 0o600)
	}
	fmt.Printf(`{"results":[%s]}`, strings.Join(out, ","))
	return err
}

// playing gives a driver that does what is said, and the lines that it logs.
func playing(t *testing.T, what string) (*Driver, *[]string) {
	t.Helper()
	t.Setenv(play, what)
	var lines []string
	d, err := New([]string{os.Args[0], "one", "two"}, func(line string) { lines = append(lines, line) })
	if err != nil {
		t.Fatal(err)
	}
	return d, &lines
}

func TestTheListOfTheApplication(t *testing.T) {
	d, _ := playing(t, `print {"objects":[{"id":"a","revision":"r one","edited":true,"body":{"n":12345678901234567891,"s":"<&>","l":[ 1 ]}}, {"id":"b","revision":"2","body":{}}]}`+"\n")
	got, err := d.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a" || got[0].Revision != "r one" || !got[0].Edited || got[1].ID != "b" || got[1].Revision != "2" || got[1].Edited {
		t.Errorf("the list is %+v", got)
	}
	if body := string(got[0].Body); body != `{"n":12345678901234567891,"s":"<&>","l":[ 1 ]}` {
		t.Errorf("the body is %s, want it as the driver wrote it", body)
	}
	d, _ = playing(t, `print {"objects":[]}`)
	if got, err := d.List(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("an empty application is %v, %v", got, err)
	}
}

func TestWhatTheDriverIsGiven(t *testing.T) {
	note := filepath.Join(t.TempDir(), "note")
	d, _ := playing(t, "note "+note)
	changes := []bridge.Change{{ID: "a", Body: []byte("{\n  \"n\": 12345678901234567891,\n  \"s\": \"<&>\"\n}\n"), Revision: "r 1"}, {ID: "b", Body: []byte(`{}`)}}
	for want, call := range map[string]func() error{
		"one two list\n": func() error { _, err := d.List(t.Context()); return err },
		`one two put` + "\n" + `{"objects":[{"id":"a","revision":"r 1","body":{"n":12345678901234567891,"s":"<&>"}},{"id":"b","revision":"","body":{}}]}` + "\n": func() error {
			_, err := d.Put(t.Context(), changes)
			return err
		},
		`one two remove` + "\n" + `{"objects":[{"id":"a","revision":"r 1"}]}` + "\n": func() error {
			_, err := d.Remove(t.Context(), []bridge.Change{{ID: "a", Revision: "r 1"}})
			return err
		},
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(note); err != nil || string(got) != want {
			t.Errorf("the driver was given %s, %v, want %s", got, err, want)
		}
	}
}

func TestObjectsArePutAndRemoved(t *testing.T) {
	d, _ := playing(t, `print {"results":[
		{"id":"a","now":{"revision":"2","body":{"v":1}}},
		{"id":"b","now":{"revision":"5","edited":true,"body":{"v":0}},"error":"no such credential"},
		{"id":"c","error":"it is at another revision"}]}`)
	changes := []bridge.Change{{ID: "a", Body: []byte(`{"v":1}`), Revision: "1"}, {ID: "b", Body: []byte(`{}`)}, {ID: "c", Body: []byte(`{}`)}, {ID: "d", Body: []byte(`{}`)}}
	for name, call := range map[string]func() (map[string]bridge.Reply, error){
		"put":    func() (map[string]bridge.Reply, error) { return d.Put(t.Context(), changes) },
		"remove": func() (map[string]bridge.Reply, error) { return d.Remove(t.Context(), changes) },
	} {
		got, err := call()
		if err != nil || len(got) != 3 {
			t.Fatalf("%s: %v, %v", name, got, err)
		}
		if a := got["a"]; a.Err != nil || a.Now == nil || a.Now.ID != "a" || a.Now.Revision != "2" || a.Now.Edited || string(a.Now.Body) != `{"v":1}` {
			t.Errorf("%s: a is %+v", name, a)
		}
		if b := got["b"]; b.Err == nil || b.Err.Error() != "no such credential" || b.Now == nil || !b.Now.Edited || b.Now.Revision != "5" {
			t.Errorf("%s: b is %+v", name, b)
		}
		if c := got["c"]; c.Err == nil || c.Now != nil {
			t.Errorf("%s: c is %+v", name, c)
		}
		if _, there := got["d"]; there {
			t.Errorf("%s: there is a reply for an object of which the driver said nothing", name)
		}
	}
}

// What cannot be understood counts for nothing: a list with a part missing would look as if the objects had been removed.
func TestAnOutputThatIsNotWholeIsAnError(t *testing.T) {
	for name, out := range map[string]string{
		"nothing":                     "",
		"no JSON":                     "Error: no database",
		"cut off":                     `{"objects":[{"id":"a","revision":"1","body":{}}`,
		"cut off after the list":      `{"objects":[{"id":"a","revision":"1","body":{}}]`,
		"something after it":          `{"objects":[]} and more`,
		"two of them":                 `{"objects":[]}{"objects":[]}`,
		"no list":                     `{}`,
		"a list that is null":         `{"objects":null}`,
		"an object that is null":      `{"objects":[null]}`,
		"a list that is an object":    `{"objects":{"a":1}}`,
		"the answer of another verb":  `{"results":[]}`,
		"a field beside it":           `{"objects":[],"next":"page 2"}`,
		"a field before it":           `{"next":"page 2","objects":[]}`,
		"a field that nobody knows":   `{"objects":[{"id":"a","revision":"1","edit":true,"body":{}}]}`,
		"an object with no ID":        `{"objects":[{"revision":"1","body":{}}]}`,
		"an object with no body":      `{"objects":[{"id":"a","revision":"1"}]}`,
		"a revision that is a number": `{"objects":[{"id":"a","revision":1,"body":{}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := playing(t, "print "+out)
			if got, err := d.List(t.Context()); err == nil || got != nil {
				t.Errorf("the list is %v, %v, want an error and no list", got, err)
			}
		})
	}
	for name, out := range map[string]string{
		"two replies for one object":           `{"results":[{"id":"a"},{"id":"a"}]}`,
		"a reply for another object":           `{"results":[{"id":"b"}]}`,
		"a reply with an ID of its own inside": `{"results":[{"id":"a","now":{"id":"b","revision":"1","body":{}}}]}`,
		"a version without a body":             `{"results":[{"id":"a","now":{"revision":"1"}}]}`,
		"the answer of another verb":           `{"objects":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := playing(t, "print "+out)
			if got, err := d.Put(t.Context(), []bridge.Change{{ID: "a", Body: []byte(`{}`)}}); err == nil || got != nil {
				t.Errorf("the replies are %v, %v, want an error and none", got, err)
			}
		})
	}
}

// Whoever stops to read at the first fault ends a driver in the middle of its work.
func TestADriverWithAnOutputThatCannotBeUsedComesToItsEnd(t *testing.T) {
	end := filepath.Join(t.TempDir(), "end")
	d, _ := playing(t, "continues "+end)
	if _, err := d.Put(t.Context(), nil); err == nil {
		t.Error("want an error")
	}
	if _, err := os.Stat(end); err != nil {
		t.Errorf("the driver was cut off: %v", err)
	}
}

func TestNoDriverIsStartedForOneWhoIsGone(t *testing.T) {
	note := filepath.Join(t.TempDir(), "note")
	d, _ := playing(t, "note "+note)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.List(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("the error is %v", err)
	}
	if _, err := os.Stat(note); err == nil {
		t.Error("the driver ran")
	}
}

func TestADriverThatFailsSaysWhy(t *testing.T) {
	d, lines := playing(t, `fail {"objects":[]}`)
	got, err := d.List(t.Context())
	if err == nil || got != nil || !strings.Contains(err.Error(), "the connection was refused") || strings.Contains(err.Error(), "it goes wrong") {
		t.Errorf("the list is %v, %v, want the last line that the driver wrote", got, err)
	}
	if want := []string{"it goes wrong", "the connection was refused"}; !slices.Equal(*lines, want) {
		t.Errorf("the log has %q, want %q", *lines, want)
	}
	d, _ = playing(t, `fail {"results":[{"id":"a"}]}`)
	if got, err := d.Put(t.Context(), []bridge.Change{{ID: "a", Body: []byte(`{}`)}}); err == nil || got != nil {
		t.Errorf("the replies are %v, %v, want none of a driver that failed", got, err)
	}
}

func TestALineOfADriverIsCutShort(t *testing.T) {
	var lines []string
	w := &lineWriter{log: func(line string) { lines = append(lines, line) }}
	for _, part := range []string{"one\ntw", "o\r\n\n", "long ", strings.Repeat("x", 3*maxLine)} {
		if n, err := w.Write([]byte(part)); n != len(part) || err != nil {
			t.Errorf("the write is %d, %v", n, err)
		}
	}
	if len(w.line) > maxLine+1 {
		t.Errorf("%d bytes of a line are kept", len(w.line))
	}
	_, _ = w.Write([]byte("\nlast"))
	w.end()
	if want := []string{"one", "two", "long " + strings.Repeat("x", maxLine-5) + "...", "last"}; !slices.Equal(lines, want) || w.last != "last" {
		t.Errorf("the lines are %.100q", lines)
	}
}

func TestADriverThatDoesNotStopWritingIsLetGo(t *testing.T) {
	d, _ := playing(t, "endless")
	d.maxOutput = 1 << 20
	began := time.Now()
	if _, err := d.List(t.Context()); err == nil || !strings.Contains(err.Error(), "1 MiB") {
		t.Errorf("the error is %v, want the limit", err)
	}
	if time.Since(began) > 10*time.Second {
		t.Errorf("it took %s", time.Since(began))
	}
}

// A process that the driver leaves behind can write to the application later, when nobody waits for it.
func TestADriverThatLeavesAProcessBehindHasFailed(t *testing.T) {
	d, lines := playing(t, `leaves {"objects":[]}`)
	d.grace = 200 * time.Millisecond
	began := time.Now()
	if got, err := d.List(t.Context()); err == nil || got != nil || !strings.Contains(err.Error(), "behind") {
		t.Errorf("the list is %v, %v, want an error", got, err)
	}
	if time.Since(began) > 10*time.Second {
		t.Errorf("it took %s", time.Since(began))
	}
	var pid int
	if _, err := fmt.Sscanf(strings.Join(*lines, " "), "left %d", &pid); err != nil {
		t.Fatal(err)
	}
	if left, err := os.FindProcess(pid); err == nil {
		_ = left.Kill()
	}
}

func TestADriverHasToBeThere(t *testing.T) {
	for name, command := range map[string][]string{"none": nil, "an empty one": {""}, "one that is not there": {filepath.Join(t.TempDir(), "driver")}} {
		if _, err := New(command, nil); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// The bridge and a driver together: what goes in on one side comes out on the other.
func TestABridgeWithADriver(t *testing.T) {
	root := t.TempDir()
	app := application(filepath.Join(root, "app.json"))
	d, _ := playing(t, "file "+string(app))
	if err := os.Mkdir(filepath.Join(root, "synced"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := bridge.Open(bridge.Settings{
		Volume: root, Synced: "synced", State: "state", App: d, Options: bridge.Options{RemoveObjects: true, MaxRemovals: 1},
		Canonical: func(_ string, raw []byte) ([]byte, error) { return append(slices.Clone(raw), '\n'), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	file := func(id string) string { return filepath.Join(root, "synced", id+".json") }
	pass := func() {
		t.Helper()
		r, err := b.Pass(t.Context(), func() bool { return true })
		if err == nil {
			err = r.Answer()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b"} {
		if err := os.WriteFile(file(id), []byte(`{"v":"git"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	objects, err := app.read()
	if err != nil || string(objects["a"].Body) != `{"v":"git"}` || len(objects) != 2 {
		t.Fatalf("the application has %v, %v", objects, err)
	}
	if err := os.WriteFile(string(app), []byte(`{"a":{"body":{"v":"app"},"revision":7},"b":{"body":{"v":"git"},"revision":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file("b")); err != nil {
		t.Fatal(err)
	}
	pass()
	if got, err := os.ReadFile(file("a")); err != nil || string(got) != `{"v":"app"}`+"\n" {
		t.Errorf("the file has %q, %v", got, err)
	}
	if objects, err := app.read(); err != nil || len(objects) != 1 {
		t.Errorf("the application has %v, %v, want the object of the removed file gone", objects, err)
	}
}
