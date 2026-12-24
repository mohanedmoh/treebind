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

package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/treebind/treebind/internal/bridge"
)

const (
	// maxBody is the longest question of a person that is read, 64 KiB, and readTime how long a whole request may take to come.
	maxBody  = 64 << 10
	readTime = 10 * time.Second
	// maxCall is the longest call of the agent that is taken, 32 MiB. It has up to 1,000 names of 4,095 bytes, of which JSON can make six times that.
	maxCall = 32 << 20
	// tooLong is how long a pass may take until the bridge says that it is not well: a driver that hangs would stop everything in silence.
	tooLong = 10 * time.Minute
)

// Asker is the loop, for the endpoint.
type Asker interface {
	Ask(ctx context.Context) error
	AskForPerson(ctx context.Context, take map[string]bridge.Winner) (bridge.Result, error)
	Running() time.Duration
}

// Server answers the agent and a person.
type Server struct {
	Loop Asker
	// TokenFile has the token that a request has to show. It is read again for each one, so that a Secret can be changed.
	TokenFile string
	Metrics   prometheus.Gatherer
	Log       *slog.Logger
}

// HTTP gives the server. It closes each connection after its answer: the agent would send its next call on one that a bridge which was started
// again does not know, and that call would fail.
func (s *Server) HTTP() *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sync", s.allowed(s.sync))
	mux.HandleFunc("POST /ask", s.allowed(s.ask))
	mux.HandleFunc("GET /healthz", s.health)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.Metrics, promhttp.HandlerOpts{}))
	server := &http.Server{
		Handler: mux, ReadTimeout: readTime, MaxHeaderBytes: 16 << 10, ErrorLog: slog.NewLogLogger(s.Log.Handler(), slog.LevelDebug),
	}
	server.SetKeepAlivesEnabled(false)
	return server
}

// allowed lets a request through that shows the token.
func (s *Server) allowed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, err := ReadToken(s.TokenFile)
		if err != nil {
			s.Log.Error("no request can be allowed", "error", err)
			http.Error(w, "the bridge has no token to compare with", http.StatusInternalServerError)
			return
		}
		shown, is := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		// The hashes have the same length, whatever was shown.
		want, got := sha256.Sum256(token), sha256.Sum256([]byte(shown))
		if !is || subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "the token is not the one of the bridge", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// take reads the body to its end, and answers when that cannot be done. It comes before a pass: until then the server does not notice when whoever asked
// hangs up.
func take(w http.ResponseWriter, r *http.Request, most int64, to io.Writer) bool {
	_, err := io.Copy(to, http.MaxBytesReader(w, r.Body, most))
	if err != nil {
		http.Error(w, "the body cannot be read", http.StatusBadRequest)
	}
	return err == nil
}

// ReadToken gives the token in a file. An empty one is none, or a request that shows nothing would be let through.
func ReadToken(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if data = bytes.TrimSpace(data); err == nil && len(data) == 0 {
		err = fmt.Errorf("%s is empty", path)
	}
	return data, err
}

// sync answers the hook of the agent. What the body says of the files is not needed: a pass looks at all of them.
func (s *Server) sync(w http.ResponseWriter, r *http.Request) {
	if !take(w, r, maxCall, io.Discard) {
		return
	}
	if err := s.Loop.Ask(r.Context()); err != nil {
		refuse(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func refuse(w http.ResponseWriter, err error) {
	code := http.StatusConflict
	if errors.Is(err, bridge.ErrStopped) {
		code = http.StatusServiceUnavailable
	}
	http.Error(w, err.Error(), code)
}

// Question is what a person asks: a pass, in which these sides are taken.
type Question struct {
	Take map[string]bridge.Winner `json:"take,omitempty"`
}

// Answer is what the pass did.
type Answer struct {
	Objects []Object `json:"objects"`
	// Unknown has the IDs that neither side has.
	Unknown []string `json:"unknown,omitempty"`
}

// Object is what was done with one object.
type Object struct {
	ID    string `json:"id"`
	Do    string `json:"do"`
	Why   string `json:"why,omitempty"`
	Error string `json:"error,omitempty"`
	// Again says that the file may still be written, and that the question is to be asked again.
	Again bool `json:"again,omitempty"`
	// Open says that the object is not in step.
	Open bool `json:"open,omitempty"`
}

func (s *Server) ask(w http.ResponseWriter, r *http.Request) {
	var body bytes.Buffer
	if !take(w, r, maxBody, &body) {
		return
	}
	var q Question
	in := json.NewDecoder(&body)
	in.DisallowUnknownFields()
	if err := in.Decode(&q); err != nil {
		http.Error(w, "the question cannot be read: "+err.Error(), http.StatusBadRequest)
		return
	}
	for id, side := range q.Take {
		if side != bridge.GitWins && side != bridge.AppWins {
			http.Error(w, fmt.Sprintf("the side of %q is neither git nor app", id), http.StatusBadRequest)
			return
		}
	}
	result, err := s.Loop.AskForPerson(r.Context(), q.Take)
	if err != nil {
		refuse(w, err)
		return
	}
	out := Answer{Objects: []Object{}, Unknown: result.Unknown}
	for _, o := range result.Outcomes {
		next := Object{ID: o.ID, Do: string(o.Do), Why: string(o.Why), Again: o.Why == bridge.FileMoving, Open: reasons[o.Why] != "" && actions[o.Do] == ""}
		if o.Err != nil {
			next.Error, next.Open = said(o.Err), true
		}
		out.Objects = append(out.Objects, next)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	if running := s.Loop.Running(); running > tooLong {
		http.Error(w, fmt.Sprintf("a pass has been under way for %s", running.Round(time.Second)), http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}
