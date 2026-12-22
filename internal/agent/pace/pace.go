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

// Package pace is the floor under the pull interval of an agent: the shortest time that the operator wants between
// two of its pulls, so that the agents of many Treebinds do not go to one Git host more often than the budget of the
// installation (docs/adr/0091, R-19). The operator writes it in a file of a ConfigMap that the sync pod mounts, and
// the agent reads it there. The two need no connection to each other.
package pace

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Key is the key of the floor in the ConfigMap, and the name of its file in the pod.
	Key = "pull-floor"

	// Max is the longest floor there is. The operator gives none that is longer, and a longer one that a file says is
	// this one: a wait that is many times longer could not be told from a sync that has stopped.
	Max = 24 * time.Hour

	// maxBytes is the most of the file that is read. A floor is a few bytes, and a file that is longer is not one
	// that the operator wrote.
	maxBytes = 64
)

// Format is how the operator writes a floor: whole seconds, rounded up, such as 100s, and 0s for none.
func Format(floor time.Duration) string {
	// Capped before it is rounded up, which would overflow near the longest duration.
	floor = max(min(floor, Max), 0)
	return strconv.FormatInt(int64((floor+time.Second-1)/time.Second), 10) + "s"
}

// File reads the floor from the file that the operator gives. It is safe for concurrent use.
type File struct {
	path string
	warn func(error)

	mu    sync.Mutex
	floor time.Duration
	// said is what was warned of last, so that a file that stays wrong is warned of once.
	said string
}

// Open returns the reader of the file at path, which reads it at every call of Floor. With no path there is no floor.
// warn is told of a file that is there and says no floor, and can be nil.
func Open(path string, warn func(error)) *File {
	if warn == nil {
		warn = func(error) {}
	}
	return &File{path: path, warn: warn}
}

// Floor is the floor as the file says it now, and zero when there is none. A file that is not there is no floor, which
// is what an operator that gives none leaves. A file that cannot be read, or that says no duration of zero or more, is
// no reason to pull more often than before: the floor stays the last one that was read.
func (f *File) Floor() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path == "" {
		return 0
	}
	floor, err := read(f.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		f.floor, f.said = 0, ""
	case err != nil:
		if said := err.Error(); said != f.said {
			f.said = said
			f.warn(err)
		}
	default:
		f.floor, f.said = floor, ""
	}
	return f.floor
}

// read reads a floor from the file at path. An empty file is no floor.
func read(path string) (time.Duration, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("the floor file cannot be opened: %w", err)
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return 0, fmt.Errorf("the floor file cannot be read: %w", err)
	}
	if len(content) > maxBytes {
		return 0, fmt.Errorf("the floor file %s is longer than %d bytes", path, maxBytes)
	}
	text := strings.TrimSpace(string(content))
	if text == "" {
		return 0, nil
	}
	floor, err := time.ParseDuration(text)
	if err != nil || floor < 0 {
		return 0, fmt.Errorf("the floor file %s says %q, which is no duration of zero or more", path, text)
	}
	return min(floor, Max), nil
}
