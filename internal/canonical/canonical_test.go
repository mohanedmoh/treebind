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

package canonical

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// n8n is the form of a workflow.
var n8n = Form{ID: "id", Keep: []string{"name", "nodes", "settings", "active"}}

// The bytes are a promise: they are in the repositories of people, and the ledger of the bridge has their hash. Whoever changes them, as a new
// version of Go may, changes every file.
func TestTheFormOfAnObject(t *testing.T) {
	const raw = `{
		"settings":{"z":[],"a":{}}, "name" : "Orders <a&b> \u00e9\ud83d\ude00\/\u2028\u0007\n",
		"nodes":[{"type":"b","n":1.0,"big":12345678901234567890,"e":1E2},{"type":"a"},[true,false,null]],
		"shared":[{"email":"owner"}],"id":"w1"}`
	const want = `{
  "id": "w1",
  "name": "Orders <a&b> é😀/\u2028\u0007\n",
  "nodes": [
    {
      "big": 12345678901234567890,
      "e": 1E2,
      "n": 1.0,
      "type": "b"
    },
    {
      "type": "a"
    },
    [
      true,
      false,
      null
    ]
  ],
  "settings": {
    "a": {},
    "z": []
  }
}
`
	got, err := n8n.Of("w1", []byte(raw))
	if err != nil || string(got) != want {
		t.Errorf("the form is\n%s(%v), want\n%s", got, err, want)
	}
}

func TestTheOrderAndTheSpacesDoNotMatter(t *testing.T) {
	want, err := Form{}.Of("w1", []byte(`{"a":{"b":1,"c":[1,2]},"d":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"d":"x","a":{"c":[1,2],"b":1}}`,
		"\t{ \"d\" : \"x\" ,\r\n \"a\" : { \"c\" : [ 1 , 2 ] , \"b\" : 1 } }\r\n\r\n",
		`{"d":"\u0078","\u0061":{"c":[1,2],"b":1}}`,
	} {
		if got, err := (Form{}).Of("w1", []byte(raw)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%q becomes\n%s(%v), want\n%s", raw, got, err, want)
		}
	}
}

func TestADifferenceStaysOne(t *testing.T) {
	seen := map[string]string{}
	for _, raw := range []string{
		`{}`, `{"a":null}`, `{"a":""}`, `{"a":"1"}`, `{"a":1}`, `{"a":1.0}`, `{"a":[]}`, `{"a":{}}`, `{"a":[1,2]}`, `{"a":[2,1]}`, `{"A":1}`,
		`{"a":"\u00e9"}`, `{"a":"e\u0301"}`, `{"a":"\\n"}`, `{"a":"\n"}`, `{"a":12345678901234567890}`, `{"a":12345678901234567891}`,
	} {
		got, err := Form{}.Of("w1", []byte(raw))
		if err != nil {
			t.Errorf("%s gives %v", raw, err)
		}
		if other, is := seen[string(got)]; is {
			t.Errorf("%s and %s have the same form", raw, other)
		}
		seen[string(got)] = raw
	}
}

func TestOnlyTheFieldsThatAreNamedAreKept(t *testing.T) {
	const raw = `{"id":"w1","name":"a","Name":"b","shared":[{"email":"owner"}],"nodes":[{"shared":1}]}`
	for name, c := range map[string]struct {
		form Form
		want string
	}{
		"those that are named, and the ID": {Form{ID: "id", Keep: []string{"nodes", "not there"}}, `{"id":"w1","nodes":[{"shared":1}]}`},
		"the ID is one of them":            {Form{ID: "id", Keep: []string{"id"}}, `{"id":"w1"}`},
		"no ID":                            {Form{Keep: []string{"name"}}, `{"name":"a"}`},
		"all":                              {Form{ID: "id"}, raw},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := c.form.Of("w1", []byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded(t, got), decoded(t, []byte(c.want))) {
				t.Errorf("the form is\n%swant the content of %s", got, c.want)
			}
		})
	}
}

func decoded(t *testing.T, raw []byte) (v map[string]any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&v); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	return v
}

func TestWhatHasNoFormIsRefused(t *testing.T) {
	const noObject, otherID, half = "it is not an object", `its "id" is not "w1"`, "half of a character"
	for name, c := range map[string]struct{ raw, want string }{
		"nothing":                     {"", "it is not JSON: "},
		"half":                        {"{\n  \"id\": \"w1\",\n  \"name\": \n", "it is not JSON: line 4: "},
		"a comma too many":            {"{\n  \"id\": \"w1\",\n}\n", "it is not JSON: line 3: invalid character '}'"},
		"more after it":               {`{"id":"w1"} {}`, "it is not JSON: line 1: "},
		"the marks of a merge":        {"{\n  \"id\": \"w1\",\n<<<<<<< HEAD\n", "it is not JSON: line 3: "},
		"a list":                      {`[{"id":"w1"}]`, noObject},
		"null":                        {`null`, noObject},
		"a text":                      {`"w1"`, noObject},
		"no UTF-8":                    {"{\"id\":\"w1\",\"name\":\"\xff\"}", "it is not UTF-8"},
		"another ID":                  {`{"id":"w2"}`, otherID},
		"an ID that is no text":       {`{"id":1}`, otherID},
		"an ID that is an object":     {`{"id":{"id":"w1"}}`, otherID},
		"no ID":                       {`{"name":"a"}`, otherID},
		"an ID twice":                 {`{"id":"w1","id":"w1"}`, `it has "id" twice`},
		"a field twice, deep in it":   {`{"id":"w1","nodes":[{"a":1,"b":2,"\u0061":3}]}`, `it has "a" twice`},
		"a field twice that goes":     {`{"id":"w1","other":{"a":1,"a":3}}`, `it has "a" twice`},
		"half a character":            {`{"id":"w1","name":"\ud83d"}`, half},
		"the other half":              {`{"id":"w1","name":"x\ude00"}`, half},
		"two halves the wrong way":    {`{"id":"w1","name":"\ude00\ud83d"}`, half},
		"two first halves":            {`{"id":"w1","name":"\ud83d\ud83d\ude00"}`, half},
		"half a character in a name":  {`{"id":"w1","\uD83D":1}`, half},
		"half and another escape":     {`{"id":"w1","name":"\ud83d\\ude00"}`, half},
		"half and what looks like it": {`{"id":"w1","name":"\ud83d\n00de"}`, half},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := n8n.Of("w1", []byte(c.raw))
			if err == nil || got != nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the form is %q (%v), want an error with %q", got, err, c.want)
			}
		})
	}
}

// These only look as if they were half of a character.
func TestATextWithBackslashesIsKept(t *testing.T) {
	for raw, want := range map[string]string{
		`{"a":"\\ud83d"}`:                   `\ud83d`,
		`{"a":"\\\\ud83d \\"}`:              `\\ud83d \`,
		`{"a":"\ud83d\ude00\uD83D\uDE00"}`:  "😀😀",
		`{"a":"\ufffd \uFFFD"}`:             "\ufffd \ufffd",
		`{"a":"\ud7ff\ue000"}`:              "\ud7ff\ue000",
		`{"a":"\"\u005cud83d"}`:             `"\ud83d`,
		`{"a":"C:\\users\\d800"}`:           `C:\users\d800`,
		"{\"a\":\"\ufffd\"}":                "\ufffd",
		`{"a":"\u0000"}`:                    "\x00",
		`{"a":"` + "\u2028" + `\u2029<&>"}`: "\u2028\u2029<&>",
	} {
		got, err := Form{}.Of("w1", []byte(raw))
		if err != nil {
			t.Errorf("%s gives %v", raw, err)
			continue
		}
		if v := decoded(t, got); v["a"] != want {
			t.Errorf("%s becomes %q, want %q", raw, v["a"], want)
		}
	}
}

// A file of some KiB that is nothing but lists in lists would otherwise become one of hundreds of MiB, for the spaces before each line.
func TestWhatIsNestedWithoutEndIsRefused(t *testing.T) {
	nested := func(depth int, inner string) []byte {
		return []byte(`{"a":` + strings.Repeat("[", depth) + inner + strings.Repeat("]", depth) + `}`)
	}
	if _, err := (Form{}).Of("w1", nested(200, "1")); err != nil {
		t.Errorf("200 levels give %v", err)
	}
	for name, raw := range map[string][]byte{
		"many levels":             nested(9000, "1"),
		"more than JSON may have": nested(1_000_000, "1"),
		"many values, deep":       nested(100, strings.Repeat("1,", 200_000)+"1"),
	} {
		got, err := (Form{}).Of("w1", raw)
		if err == nil || (!strings.Contains(err.Error(), "nested too deeply") && !strings.Contains(err.Error(), "max depth")) {
			t.Errorf("%s: %d bytes become %d (%v), want that it is too deep", name, len(raw), len(got), err)
		}
	}
}

func FuzzTheFormIsTheSameObject(f *testing.F) {
	for _, raw := range []string{
		`{"b":1,"a":[1.0,{"d":null,"c":"\ud83d\ude00"}]}`, `{"a":{"a":{"a":[]}}}`, `{"a":"\\ud83d","\u0000":-0e+1}`, `[1]`, `{"a":1,"a":2}`, `{"a":"\ud800"}`,
	} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		once, err := Form{}.Of("w1", raw)
		if err != nil {
			return
		}
		if !utf8.Valid(once) || once[len(once)-1] != '\n' {
			t.Errorf("%q becomes %q, which is no text that ends with a line", raw, once)
		}
		if !reflect.DeepEqual(decoded(t, once), decoded(t, raw)) {
			t.Errorf("%q becomes %q, which is another object", raw, once)
		}
		if twice, err := (Form{}).Of("w1", once); err != nil || !bytes.Equal(twice, once) {
			t.Errorf("the form of %q is %q (%v)", once, twice, err)
		}
	})
}
