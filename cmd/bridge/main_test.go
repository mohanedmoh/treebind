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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/treebind/treebind/internal/bridge"
	"github.com/treebind/treebind/internal/bridge/service"
	"github.com/treebind/treebind/internal/bridge/settings"
)

// play has the test binary be the driver of an application that is the file it names.
const play = "TREEBIND_TEST_APPLICATION"

// slow is how long that driver takes for a list.
const slow = "TREEBIND_TEST_APPLICATION_TAKES"

func TestMain(m *testing.M) {
	if path := os.Getenv(play); path != "" && len(os.Args) == 2 {
		if err := drive(path, os.Args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const (
	running    = "run"
	syncing    = "sync"
	configFlag = "--config"
	secret     = "open sesame"
)

type object struct {
	ID       string          `json:"id"`
	Revision string          `json:"revision,omitempty"`
	Body     json.RawMessage `json:"body,omitempty"`
}

func read(path string) (map[string]object, error) {
	objects := map[string]object{}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &objects)
	}
	return objects, err
}

func write(path string, objects map[string]object) error {
	data, err := json.Marshal(objects)
	if err == nil {
		err = os.WriteFile(path+".new", data, 0o600)
	}
	if err == nil {
		err = os.Rename(path+".new", path)
	}
	return err
}

func drive(path, verb string) error {
	objects, err := read(path)
	if err != nil {
		return err
	}
	if verb == "list" {
		took, _ := time.ParseDuration(os.Getenv(slow))
		time.Sleep(took)
		list := slices.AppendSeq([]object{}, maps.Values(objects))
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"objects": list})
	}
	fmt.Fprintln(os.Stderr, "a note of the driver")
	var in struct{ Objects []object }
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		return err
	}
	results := []map[string]any{}
	for _, o := range in.Objects {
		before, _ := strconv.Atoi(objects[o.ID].Revision)
		o.Revision = strconv.Itoa(before + 1)
		if objects[o.ID] = o; verb == "remove" {
			delete(objects, o.ID)
			results = append(results, map[string]any{"id": o.ID})
			continue
		}
		results = append(results, map[string]any{"id": o.ID, "now": map[string]any{"revision": o.Revision, "body": o.Body}})
	}
	if err := write(path, objects); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"results": results})
}

// safe is a buffer that the program and the test can use at once.
type safe struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (s *safe) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.out.Write(p) }
func (s *safe) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.out.String() }

// place is a volume, an application and the settings of a bridge between them.
type place struct {
	dir, app, config, token string
	port                    int
}

func newPlace(t *testing.T, objects ...object) place {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := place{
		dir: filepath.Join(dir, "volume"), app: filepath.Join(dir, "app"), config: filepath.Join(dir, "bridge.yaml"),
		token: filepath.Join(dir, "token"), port: free.Addr().(*net.TCPAddr).Port,
	}
	have := map[string]object{}
	for _, o := range objects {
		have[o.ID] = o
	}
	content := fmt.Sprintf(`
volume: %s
files: files
state: state
driver: [%q]
object:
  id: id
  keep: [text]
every: 1h
port: %d
tokenFile: %s
`, p.dir, os.Args[0], p.port, p.token)
	if err := errors.Join(free.Close(), os.MkdirAll(filepath.Join(p.dir, "files"), 0o755), write(p.app, have),
		os.WriteFile(p.config, []byte(content), 0o600), os.WriteFile(p.token, []byte(secret+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	t.Setenv(play, p.app)
	return p
}

func body(id, text string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"text":%q,"id":%q,"count":7}`, text, id))
}

func form(id, text string) string {
	return fmt.Sprintf("{\n  \"id\": %q,\n  \"text\": %q\n}\n", id, text)
}

// started runs the bridge, and gives its log and what stops it and gives its exit code.
func (p place) started(t *testing.T) (*safe, func() int) {
	t.Helper()
	log := &safe{}
	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan int, 1)
	go func() { code <- run(ctx, []string{running, configFlag, p.config}, io.Discard, log) }()
	stop := sync.OnceValue(func() int { cancel(); return <-code })
	t.Cleanup(func() { stop() })
	for range 200 {
		if answer, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", p.port)); err == nil {
			_ = answer.Body.Close()
			return log, stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the bridge does not start: %s", log)
	return nil, nil
}

// ask plays the hook of the agent.
func (p place) ask(ctx context.Context) (int, string, error) {
	url := fmt.Sprintf("http://127.0.0.1:%d/sync", p.port)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"commit":"c"}`))
	if err != nil {
		return 0, "", err
	}
	r.Header.Set("Authorization", "Bearer "+secret)
	answer, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = answer.Body.Close() }()
	said, err := io.ReadAll(answer.Body)
	return answer.StatusCode, string(said), err
}

func (p place) sync(t *testing.T) (int, string) {
	t.Helper()
	code, said, err := p.ask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return code, said
}

func (p place) file(t *testing.T, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, "files", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (p place) get(t *testing.T, path string) string {
	t.Helper()
	answer, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/%s", p.port, path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = answer.Body.Close() }()
	said, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(said)
}

// expect checks what the application has of an object.
func (p place) expect(t *testing.T, id, body string) {
	t.Helper()
	objects, err := read(p.app)
	if got := string(objects[id].Body); err != nil || got != body {
		t.Errorf("the application has of %s: %s, %v, want %s", id, got, err, body)
	}
}

func (p place) put(t *testing.T, id, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, "files", id+".json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func command(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errs bytes.Buffer
	code := run(t.Context(), args, &out, &errs)
	return code, out.String(), errs.String()
}

func TestTheBridgeKeepsAnApplicationAndADirectoryInStep(t *testing.T) {
	p := newPlace(t, object{"a", "1", body("a", "one")}, object{"b", "1", body("b", "one")})
	log, stop := p.started(t)
	if entries, err := os.ReadDir(filepath.Join(p.dir, "files")); err != nil || len(entries) != 0 {
		t.Errorf("before the agent asked the directory has %v, %v", entries, err)
	}
	// The first pass writes the files, and the second sees that they are there.
	for range 2 {
		if code, said := p.sync(t); code != http.StatusNoContent {
			t.Fatalf("a pass is answered with %d %s", code, said)
		}
	}
	if got := p.file(t, "a"); got != form("a", "one") {
		t.Errorf("the file is %s", got)
	}

	// A pull brings a change of one, and both sides change the other.
	p.put(t, "a", form("a", "two"))
	p.put(t, "b", form("b", "git"))
	changed := map[string]object{"a": {"a", "1", body("a", "one")}, "b": {"b", "2", body("b", "app")}}
	if err := write(p.app, changed); err != nil {
		t.Fatal(err)
	}
	if code, said := p.sync(t); code != http.StatusConflict || said != "1 not as in Git: b: changed on both sides\n" {
		t.Errorf("a conflict is answered with %d %s", code, said)
	}
	p.expect(t, "a", `{"id":"a","text":"two"}`)
	p.expect(t, "b", string(body("b", "app")))

	// A person ends it, without a restart.
	code, out, errs := command(t, "take", configFlag, p.config, "git", "b", "nobody")
	want := "b: import (a person chose this side)\nnobody: neither side has it\nnot in step: 1\n"
	if code != exitFailed || errs != "" || out != want {
		t.Errorf("the command ends with %d and says %s %s, want %s", code, out, errs, want)
	}
	p.expect(t, "b", `{"id":"b","text":"git"}`)
	if got := p.get(t, "metrics"); !strings.Contains(got, `treebind_bridge_driver_duration_seconds_count{verb="put"} 2`) {
		t.Errorf("the metrics do not have both calls that wrote: %s", got)
	}
	if code := stop(); code != exitOK {
		t.Errorf("the bridge ends with %d", code)
	}
	for _, want := range []string{
		`msg="the bridge starts"`, `onConflict=report removeObjects=false`, `msg="not in step" action=conflict object=b`,
		`msg=written action=import object=b why="a person chose this side"`,
		`msg="the driver says" line="a note of the driver"`, `msg="the bridge has stopped"`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log has no %s:\n%s", want, log)
		}
	}
	if strings.Contains(log.String(), secret) {
		t.Errorf("the log has the token:\n%s", log)
	}
}

func TestAPassIsNotCutOffWhenTheBridgeIsStopped(t *testing.T) {
	for what, waits := range map[string]time.Duration{
		"the agent waits": time.Minute, "the agent hung up": 200 * time.Millisecond,
	} {
		t.Run(what, func(t *testing.T) {
			p := newPlace(t, object{"a", "1", body("a", "one")})
			t.Setenv(slow, "600ms")
			_, stop := p.started(t)
			ctx, cancel := context.WithTimeout(t.Context(), waits)
			defer cancel()
			time.AfterFunc(300*time.Millisecond, func() { stop() })
			code, said, err := p.ask(ctx)
			if waits == time.Minute && (err != nil || code != http.StatusNoContent) {
				t.Errorf("the agent is answered with %d %s, %v", code, said, err)
			}
			if code := stop(); code != exitOK {
				t.Errorf("the bridge ends with %d", code)
			}
			if got := p.file(t, "a"); got != form("a", "one") {
				t.Errorf("the file is %s", got)
			}
		})
	}
}

func TestOnlyOneBridgeWorksOnAVolume(t *testing.T) {
	p := newPlace(t)
	p.started(t)
	code, _, errs := command(t, running, configFlag, p.config)
	if code != exitFailed || !strings.Contains(errs, "another bridge works on this directory") {
		t.Errorf("the second bridge ends with %d: %s", code, errs)
	}
}

func TestTheBridgeEndsWhenItCannotListen(t *testing.T) {
	p := newPlace(t)
	taken, err := net.Listen("tcp", fmt.Sprintf(":%d", p.port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	code, _, errs := command(t, running, configFlag, p.config)
	if code != exitFailed || !strings.Contains(errs, "address already in use") {
		t.Errorf("the bridge ends with %d: %s", code, errs)
	}
}

func TestWhatIsSetUpWronglyIsSaid(t *testing.T) {
	p := newPlace(t)
	content, err := os.ReadFile(p.config)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ old, new, token, want string }{
		{"every:", "more: 1\nevery:", secret, "more"},
		{"driver: [", `driver: ["/not/there", `, secret, "/not/there"},
		{"state: state", "state: files/x", secret, "inside the other"},
		{"", "", "\n", "is empty"},
	} {
		changed := strings.Replace(string(content), c.old, c.new, 1)
		err := errors.Join(os.WriteFile(p.config, []byte(changed), 0o600), os.WriteFile(p.token, []byte(c.token), 0o600))
		if err != nil {
			t.Fatal(err)
		}
		code, _, errs := command(t, running, configFlag, p.config)
		if code != exitConfig || !strings.Contains(errs, c.want) {
			t.Errorf("the bridge ends with %d: %s, want %s", code, errs, c.want)
		}
	}
}

func TestTheProgramIsCopiedIntoADirectory(t *testing.T) {
	dir := t.TempDir()
	// A second start of the pod finds the first copy, which may be running.
	for range 2 {
		if code, _, errs := command(t, "install", dir); code != exitOK {
			t.Fatalf("it ends with %d: %s", code, errs)
		}
	}
	want, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "treebind-bridge")
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("the copy has %d bytes, %v, want %d", len(got), err, len(want))
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("the copy has the mode %v, %v", info.Mode(), err)
	}
	for _, app := range settings.Apps {
		script := filepath.Join(dir, app.File)
		if got, err := os.ReadFile(script); err != nil || len(got) == 0 || !bytes.Equal(got, app.Script) {
			t.Errorf("the driver %s has %d bytes, %v", app.File, len(got), err)
		}
		if info, err := os.Stat(script); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("the driver has the mode %v, %v", info.Mode(), err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1+len(settings.Apps) {
		t.Errorf("the directory has %v, %v", entries, err)
	}
	if code, _, errs := command(t, "install", filepath.Join(dir, "none")); code != exitFailed || errs == "" {
		t.Errorf("without a directory it ends with %d: %s", code, errs)
	}

	// A copy that cannot get its name does not stay.
	taken := t.TempDir()
	if err := os.Mkdir(filepath.Join(taken, "treebind-bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, errs := command(t, "install", taken)
	if entries, err := os.ReadDir(taken); code != exitFailed || err != nil || len(entries) != 1 {
		t.Errorf("where the name is taken it ends with %d: %s, and leaves %v, %v", code, errs, entries, err)
	}
}

func TestACommandThatIsNone(t *testing.T) {
	for _, line := range []string{
		"", "go", "--help", "run now", "run --port 1", "install", "install a b", "sync a",
		"take", "take git", "take app", "take report a", "take a git",
	} {
		code, out, errs := command(t, strings.Fields(line)...)
		if code != exitConfig || out != "" || errs != usage {
			t.Errorf("%q ends with %d: %s %s", line, code, out, errs)
		}
	}
}

// stopped is the ID of an object of an answer in whose place the bridge says that it has stopped.
const stopped = "the bridge is stopped"

// answering plays the endpoint of the bridge with these answers, and gives what it was asked.
func answering(t *testing.T, p place, code int, answers ...service.Answer) *[]string {
	t.Helper()
	var asked []string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		question, err := io.ReadAll(r.Body)
		shown := r.Header.Get("Authorization")
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/ask" || shown != "Bearer "+secret {
			t.Errorf("the request is %s %s %v, %v", r.Method, r.URL, r.Header, err)
		}
		asked = append(asked, strings.TrimSpace(string(question)))
		if code != http.StatusOK {
			http.Error(w, "no connection", code)
			return
		}
		next := answers[0]
		if len(answers) > 1 {
			answers = answers[1:]
		}
		if len(next.Objects) > 0 && next.Objects[0].ID == stopped {
			http.Error(w, stopped, http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(next)
	}))
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p.port))
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return &asked
}

func TestWhatAPersonIsTold(t *testing.T) {
	const chosen, still = "a person chose this side", "the file may still be written"
	wrote := service.Object{ID: "a", Do: string(bridge.Import), Why: chosen}
	conflict := service.Object{ID: "a", Do: "conflict", Why: "changed on both sides", Open: true}
	failed := func(id, why string) service.Object {
		return service.Object{ID: id, Do: string(bridge.Import), Why: chosen, Error: why, Open: true}
	}
	moving := func(id string) service.Object { return service.Object{ID: id, Do: "wait", Why: still, Again: true} }
	answer := func(objects ...service.Object) service.Answer { return service.Answer{Objects: objects} }
	const nothing, takeA = `{}`, `{"take":{"a":"app"}}`
	for _, c := range []struct {
		what, line string
		answers    []service.Answer
		code       int
		asked      []string
		out        string
	}{
		{"all are in step", syncing, []service.Answer{{}}, exitOK, []string{nothing}, "in step\n"},
		{"one was written", syncing, []service.Answer{answer(wrote)}, exitOK, []string{nothing},
			"a: import (a person chose this side)\nin step\n"},
		{"one is not in step", syncing, []service.Answer{answer(conflict)}, exitFailed, []string{nothing},
			"a: conflict (changed on both sides)\nnot in step: 1\n"},
		{"one failed", syncing, []service.Answer{answer(failed("a", "no\x1b[2J such"))}, exitFailed, []string{nothing},
			`a: import ("no\x1b[2J such")` + "\nnot in step: 1\n"},
		{"files that may still be written are looked at again", "take git a b c", []service.Answer{
			answer(wrote, moving("b"), failed("c", "no"), moving("d")),
			answer(service.Object{ID: "b", Do: string(bridge.Import)}, failed("c", "still no")),
		}, exitFailed, []string{`{"take":{"a":"git","b":"git","c":"git"}}`, `{"take":{"b":"git"}}`},
			"a: import (a person chose this side)\nb: import\nc: import (still no)\nnot in step: 1\n"},
		{"what ended meanwhile is not said", syncing, []service.Answer{answer(conflict, moving("b")), answer()}, exitOK,
			[]string{nothing, nothing}, "in step\n"},
		{"and only once", "take app a", []service.Answer{answer(moving("a"))}, exitFailed, []string{takeA, takeA},
			"a: wait (the file may still be written)\nnot in step: 1\n"},
		{"one that nobody has", "take app a", []service.Answer{{Unknown: []string{"a"}}}, exitFailed, []string{takeA},
			"a: neither side has it\nnot in step: 1\n"},
	} {
		t.Run(c.what, func(t *testing.T) {
			p := newPlace(t)
			asked := answering(t, p, http.StatusOK, c.answers...)
			args := slices.Insert(strings.Fields(c.line), 1, configFlag, p.config)
			code, out, errs := command(t, args...)
			if code != c.code || out != c.out || errs != "" {
				t.Errorf("the command ends with %d, want %d, and says\n%s%s\nwant\n%s", code, c.code, out, errs, c.out)
			}
			if !slices.Equal(*asked, c.asked) {
				t.Errorf("the bridge was asked %q, want %q", *asked, c.asked)
			}
		})
	}
}

// What the first answer says was done, and the application has it.
func TestWhatWasDoneIsSaidAlsoWhenTheSecondQuestionFails(t *testing.T) {
	p := newPlace(t)
	asked := answering(t, p, http.StatusOK, service.Answer{Objects: []service.Object{
		{ID: "a", Do: string(bridge.Import), Why: string(bridge.Chosen)},
		{ID: "b", Do: string(bridge.Wait), Why: string(bridge.FileMoving), Again: true},
	}}, service.Answer{Objects: []service.Object{{ID: stopped}}})
	code, out, errs := command(t, "take", configFlag, p.config, "git", "a", "b")
	const want = "a: import (a person chose this side)\nb: wait (the file may still be written)\n"
	if code != exitFailed || out != want || errs != "treebind-bridge: "+stopped+"\n" {
		t.Errorf("it ends with %d: %s %s", code, out, errs)
	}
	if len(*asked) != 2 {
		t.Errorf("the bridge was asked %q", *asked)
	}
}

func TestAPassThatFailedIsSaid(t *testing.T) {
	p := newPlace(t)
	code, _, errs := command(t, syncing, configFlag, p.config)
	if code != exitFailed || !strings.Contains(errs, "refused") {
		t.Errorf("with no bridge it ends with %d: %s", code, errs)
	}
	answering(t, p, http.StatusConflict)
	code, out, errs := command(t, syncing, configFlag, p.config)
	if code != exitFailed || out != "" || errs != "treebind-bridge: no connection\n" {
		t.Errorf("it ends with %d: %s %s", code, out, errs)
	}
}
