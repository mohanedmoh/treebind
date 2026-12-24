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
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/treebind/treebind/internal/bridge"
	"github.com/treebind/treebind/internal/bridge/service"
	"github.com/treebind/treebind/internal/bridge/settings"
)

// errOpen says that something is not in step.
var errOpen = errors.New("not in step")

// ask has the bridge that runs here make a pass in which a person took these sides, and says what it did.
//
// A file that the bridge had not seen as it is may still be written, and nothing is done with it. The next pass
// knows, so there is a second one then, for what is left of the choices.
func ask(ctx context.Context, s settings.Settings, take map[string]bridge.Winner, stdout io.Writer) error {
	answer, err := request(ctx, s, take)
	if err != nil {
		return err
	}
	objects := map[string]service.Object{}
	waits := false
	for _, o := range answer.Objects {
		objects[o.ID] = o
		waits = waits || o.Again
	}
	if waits {
		maps.DeleteFunc(take, func(id string, _ bridge.Winner) bool { return !objects[id].Again })
		next, err := request(ctx, s, take)
		if err != nil {
			// What the first pass wrote is written all the same.
			tell(stdout, objects, answer.Unknown)
			return err
		}
		maps.DeleteFunc(objects, func(_ string, o service.Object) bool { return o.Again || o.Open })
		for _, o := range next.Objects {
			objects[o.ID] = o
		}
		answer.Unknown = append(answer.Unknown, next.Unknown...)
	}

	if open := tell(stdout, objects, answer.Unknown); open > 0 {
		_, _ = fmt.Fprintf(stdout, "not in step: %d\n", open)
		return errOpen
	}
	_, _ = fmt.Fprintln(stdout, "in step")
	return nil
}

// tell writes a line for each object, and gives the number of those that are not in step.
func tell(stdout io.Writer, objects map[string]service.Object, unknown []string) int {
	open := len(unknown)
	for _, id := range slices.Sorted(maps.Keys(objects)) {
		o := objects[id]
		if o.Open || o.Again {
			open++
		}
		line := printable(id) + ": " + o.Do
		if why := printable(strings.TrimSpace(o.Error)); why != "" {
			line += " (" + why + ")"
		} else if o.Why != "" {
			line += " (" + o.Why + ")"
		}
		_, _ = fmt.Fprintln(stdout, line)
	}
	for _, id := range unknown {
		_, _ = fmt.Fprintln(stdout, printable(id)+": neither side has it")
	}
	return open
}

// printable gives a text as it is, or with quotes when it has something that a terminal would do and not show. It can
// come from a repository.
func printable(text string) string {
	if strings.ContainsFunc(text, func(r rune) bool { return !strconv.IsPrint(r) }) {
		return strconv.Quote(text)
	}
	return text
}

func request(ctx context.Context, s settings.Settings, take map[string]bridge.Winner) (service.Answer, error) {
	var answer service.Answer
	token, err := service.ReadToken(s.TokenFile)
	if err != nil {
		return answer, configError{fmt.Errorf("the token cannot be read: %w", err)}
	}
	question, err := json.Marshal(service.Question{Take: take})
	if err != nil {
		return answer, err
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/ask", s.Port)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(question))
	if err != nil {
		return answer, err
	}
	r.Header.Set("Authorization", "Bearer "+string(token))
	// No proxy and no time limit: a pass takes as long as the driver does.
	got, err := (&http.Client{Transport: &http.Transport{}}).Do(r)
	if err != nil {
		return answer, err
	}
	defer func() { _ = got.Body.Close() }()
	said, err := io.ReadAll(got.Body)
	if err != nil {
		return answer, err
	}
	if got.StatusCode != http.StatusOK {
		return answer, errors.New(printable(strings.TrimSpace(string(said))))
	}
	return answer, json.Unmarshal(said, &answer)
}
