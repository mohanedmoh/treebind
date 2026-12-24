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

// Package driver runs the command that stands between the bridge and one application, as n8n (docs/adr/0100). The person who installs the bridge names
// the command. Nothing in the repository or in the application can.
//
// The command is run once for each call, with a verb as its last argument: list, put or remove. It reads JSON, writes JSON, and what it writes to its
// error output goes to the log.
package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/bridge"
)

const (
	// maxOutput is the most that a driver may write, 256 MiB. All of it is held in memory.
	maxOutput = 256 << 20
	// maxLine is the longest line of a driver in the log, and the longest reason.
	maxLine = 1000
	// grace is how long the output of a driver that ended may stay open.
	grace = 5 * time.Second
)

// Driver is an application behind a command.
type Driver struct {
	command   []string
	log       func(line string)
	maxOutput int64
	grace     time.Duration
}

var _ bridge.App = (*Driver)(nil)

// New gives a driver, once its program was found. log gets each line that the command writes to its error output, and can be nil.
func New(command []string, log func(line string)) (*Driver, error) {
	if len(command) == 0 {
		return nil, errors.New("the driver has no command")
	}
	if _, err := exec.LookPath(command[0]); err != nil {
		return nil, fmt.Errorf("the driver is not there: %w", err)
	}
	if log == nil {
		log = func(string) {}
	}
	return &Driver{command: slices.Clone(command), log: log, maxOutput: maxOutput, grace: grace}, nil
}

var errTooMuch = errors.New("the output is too large")

// object is an object in what a driver writes and is given.
type object struct {
	ID       string          `json:"id"`
	Revision string          `json:"revision"`
	Edited   bool            `json:"edited,omitempty"`
	Body     json.RawMessage `json:"body,omitempty"`
}

// listed gives the object to the bridge.
func (o object) listed() (*bridge.Listed, error) {
	if len(o.Body) == 0 {
		return nil, fmt.Errorf("%q has no body", o.ID)
	}
	return &bridge.Listed{ID: o.ID, Body: o.Body, Revision: o.Revision, Edited: o.Edited}, nil
}

// result is what became of one change.
type result struct {
	ID    string  `json:"id"`
	Now   *object `json:"now"`
	Error string  `json:"error"`
}

// List runs the command with the verb list.
func (d *Driver) List(ctx context.Context) ([]bridge.Listed, error) {
	var out []bridge.Listed
	err := d.run(ctx, "list", nil, func(r io.Reader) error {
		return each(r, "objects", func(o object) error {
			if o.ID == "" {
				return errors.New("an object has no ID")
			}
			l, err := o.listed()
			if err == nil {
				out = append(out, *l)
			}
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Put runs the command with the verb put.
func (d *Driver) Put(ctx context.Context, changes []bridge.Change) (map[string]bridge.Reply, error) {
	return d.write(ctx, "put", changes)
}

// Remove runs the command with the verb remove.
func (d *Driver) Remove(ctx context.Context, changes []bridge.Change) (map[string]bridge.Reply, error) {
	return d.write(ctx, "remove", changes)
}

func (d *Driver) write(ctx context.Context, verb string, changes []bridge.Change) (map[string]bridge.Reply, error) {
	in := struct {
		Objects []object `json:"objects"`
	}{Objects: make([]object, 0, len(changes))}
	given := map[string]bool{}
	for _, c := range changes {
		in.Objects = append(in.Objects, object{ID: c.ID, Revision: c.Revision, Body: c.Body})
		given[c.ID] = true
	}
	replies := map[string]bridge.Reply{}
	err := d.run(ctx, verb, in, func(r io.Reader) error {
		return each(r, "results", func(r result) error {
			if !given[r.ID] {
				return fmt.Errorf("it says what became of %q, which it was not given, or says it twice", r.ID)
			}
			delete(given, r.ID)
			reply := bridge.Reply{}
			if r.Error != "" {
				reply.Err = errors.New(short(r.Error))
			}
			if r.Now != nil {
				if r.Now.ID != "" && r.Now.ID != r.ID {
					return fmt.Errorf("%q has another ID now, %q", r.ID, r.Now.ID)
				}
				r.Now.ID = r.ID
				var err error
				if reply.Now, err = r.Now.listed(); err != nil {
					return err
				}
			}
			replies[r.ID] = reply
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return replies, nil
}

// each reads an object with one field, which is a list, and gives its elements one after the other. Anything else is an error, also a field that is not
// known: a driver that misspells "edited" would have an edit of a person written over.
func each[T any](r io.Reader, field string, do func(T) error) error {
	in := json.NewDecoder(r)
	in.DisallowUnknownFields()
	for _, want := range []json.Token{json.Delim('{'), field, json.Delim('[')} {
		if got, err := in.Token(); err != nil || got != want {
			return errors.Join(fmt.Errorf("it does not begin with {%q: [", field), whole(err))
		}
	}
	for in.More() {
		var next *T
		if err := in.Decode(&next); err != nil {
			return whole(err)
		}
		if next == nil {
			return fmt.Errorf("one of the %s is null", field)
		}
		if err := do(*next); err != nil {
			return err
		}
	}
	for _, want := range []json.Token{json.Delim(']'), json.Delim('}')} {
		if got, err := in.Token(); err != nil || got != want {
			return errors.Join(fmt.Errorf("there is something beside the %s", field), whole(err))
		}
	}
	if _, err := in.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("there is something after the %s", field)
	}
	return nil
}

// whole is the error of an output that ends too early.
func whole(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// run runs the command to its end, and gives what it writes to read. It is not cut off when the context ends: an object that was left halfway is one that
// a person has to look at. What it wrote counts only when it ended well and read could use all of it.
func (d *Driver) run(ctx context.Context, verb string, in any, read func(io.Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	errs := &lineWriter{log: d.log}
	out, writes := io.Pipe()
	command := exec.Command(d.command[0], append(slices.Clone(d.command[1:]), verb)...)
	command.Stdout, command.Stderr, command.WaitDelay = writes, errs, d.grace
	if in != nil {
		var given bytes.Buffer
		encoder := json.NewEncoder(&given)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(in); err != nil {
			return err
		}
		command.Stdin = &given
	}
	understood := make(chan error, 1)
	go func() {
		limited := &io.LimitedReader{R: out, N: d.maxOutput + 1}
		err := read(limited)
		// It writes to its end whatever it was that could not be used, but not for ever.
		_, _ = io.Copy(io.Discard, limited)
		if limited.N == 0 {
			err = errTooMuch
		}
		// A driver that is not at its end yet cannot write any more, and ends for it.
		_ = out.Close()
		understood <- err
	}()
	err := command.Run()
	_ = writes.Close()
	unusable := <-understood
	errs.end()
	switch {
	case errors.Is(unusable, errTooMuch):
		return fmt.Errorf("the driver writes more than %d MiB (%s)", d.maxOutput>>20, verb)
	case errors.Is(err, exec.ErrWaitDelay):
		return fmt.Errorf("the driver left a process behind when it had ended (%s)", verb)
	case unusable != nil && err == nil:
		return fmt.Errorf("the output of the driver cannot be used (%s): %w", verb, unusable)
	case err != nil && errs.last != "":
		return fmt.Errorf("the driver failed (%s): %w: %s", verb, err, errs.last)
	case err != nil:
		return fmt.Errorf("the driver failed (%s): %w", verb, err)
	}
	return nil
}

// lineWriter gives what is written to it to a log, line by line, without the empty ones.
type lineWriter struct {
	log  func(string)
	line []byte
	last string
}

func (w *lineWriter) Write(data []byte) (int, error) {
	for part := range bytes.SplitAfterSeq(data, []byte("\n")) {
		// What is longer than a line may be is not kept.
		w.line = append(w.line, part[:min(len(part), max(0, maxLine+1-len(w.line)))]...)
		if bytes.HasSuffix(part, []byte("\n")) {
			w.end()
		}
	}
	return len(data), nil
}

// end is the end of a line.
func (w *lineWriter) end() {
	if line := short(strings.TrimSpace(string(w.line))); line != "" {
		w.last = line
		w.log(line)
	}
	w.line = w.line[:0]
}

func short(text string) string {
	if len(text) <= maxLine {
		return text
	}
	return strings.ToValidUTF8(text[:maxLine], "") + "..."
}
