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

// Package canonical gives the one form in which a JSON object of an application is written to a file, and compared (docs/adr/0098).
//
// An application writes the same object in another order, or with other spaces, from one version of it to the next, and beside what a person made it
// has times and counters. Without one form of it each of these would be a commit.
package canonical

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// Form says what of an object goes into its file.
type Form struct {
	// ID is the field that has the ID of the object. It is always kept. With no name the object does not say its ID.
	ID string
	// Keep has the other fields of the object that are kept, or none to keep all. What a file is to have is named, and not what it is not to have: a
	// new version of an application adds fields, and one of them can be the name of a person.
	Keep []string
}

// maxSpaces is the most by which all lines of an object together are moved in, 5 MiB, which is more than a file may have (docs/adr/0097). The files
// come from a repository. One of some KiB that is lists in lists would become one of hundreds of MiB.
const maxSpaces = 5 << 20

// Of gives the form of an object: the fields that are kept, those of each object in the order of their names, on lines of their own. A number
// stays as it is written, because to read it as one can change it.
//
// The object has to say the ID that is given. What two programs would not read alike is refused, since the application would get something else
// than what the file shows, and so is what cannot be written again as it was read.
func (f Form) Of(id string, raw []byte) ([]byte, error) {
	object, err := read(raw)
	if err != nil {
		return nil, err
	}
	if f.ID != "" && object[f.ID] != id {
		return nil, fmt.Errorf("its %q is not %q", f.ID, id)
	}
	if len(f.Keep) > 0 {
		maps.DeleteFunc(object, func(name string, _ any) bool { return name != f.ID && !slices.Contains(f.Keep, name) })
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(object); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// read reads an object. encoding/json alone takes the last of two fields with the same name, and puts another character in the place of what is
// not UTF-8 and of half a character, all without a word.
func read(raw []byte) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("it is not UTF-8")
	}
	// The whole text first. The reader below gives the parts of it before it knows the end, and has no limit to how deep they are.
	var whole json.RawMessage
	if err := json.Unmarshal(raw, &whole); err != nil {
		if syntax := (*json.SyntaxError)(nil); errors.As(err, &syntax) {
			err = fmt.Errorf("line %d: %w", 1+bytes.Count(raw[:syntax.Offset], []byte("\n")), err)
		}
		return nil, fmt.Errorf("it is not JSON: %w", err)
	}
	if halfCharacter(raw) {
		return nil, errors.New("it has half of a character, a \\ud800 to \\udfff without the other half")
	}
	r := reader{Decoder: json.NewDecoder(bytes.NewReader(raw))}
	r.UseNumber()
	value, err := r.value(1)
	if err != nil {
		return nil, err
	}
	object, is := value.(map[string]any)
	if !is {
		return nil, errors.New("it is not an object")
	}
	return object, nil
}

// halfCharacter says whether a text that is JSON has one half of a character that is written as two escapes, without the other.
func halfCharacter(raw []byte) bool {
	half := func(at int) rune {
		if !bytes.HasPrefix(raw[at:], []byte(`\u`)) {
			return 0
		}
		code, _ := strconv.ParseUint(string(raw[at+2:at+6]), 16, 16)
		return rune(code)
	}
	for at := 0; at < len(raw); at++ {
		if raw[at] != '\\' {
			continue
		}
		if first := half(at); utf16.IsSurrogate(first) {
			if utf16.DecodeRune(first, half(at+6)) == utf8.RuneError {
				return true
			}
			at += 10
		}
		at++
	}
	return false
}

// reader reads a text that is known to be JSON.
type reader struct {
	*json.Decoder
	// spaces counts by how much the lines were moved in so far.
	spaces int
}

// value reads the next value, whose parts are moved in by a level.
func (r *reader) value(level int) (any, error) {
	token, err := r.Token()
	switch {
	case err != nil:
		return nil, err
	case token == json.Delim('{'):
		return r.object(level)
	case token == json.Delim('['):
		return r.list(level)
	}
	return token, nil
}

func (r *reader) object(level int) (any, error) {
	object := map[string]any{}
	for r.More() {
		token, err := r.Token()
		if err != nil {
			return nil, err
		}
		name, _ := token.(string)
		if _, twice := object[name]; twice {
			return nil, fmt.Errorf("it has %q twice in one object", name)
		}
		if object[name], err = r.part(level); err != nil {
			return nil, err
		}
	}
	_, err := r.Token()
	return object, err
}

func (r *reader) list(level int) (any, error) {
	list := []any{}
	for r.More() {
		value, err := r.part(level)
		if err != nil {
			return nil, err
		}
		list = append(list, value)
	}
	_, err := r.Token()
	return list, err
}

// part reads a value that begins a line.
func (r *reader) part(level int) (any, error) {
	if r.spaces += 2 * level; r.spaces > maxSpaces {
		return nil, errors.New("it is nested too deeply")
	}
	return r.value(level + 1)
}
