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

package controller

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/client-go/rest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// authFailedMessage is what the filter of controller-runtime writes when its authenticator returns an error. The wrapper
// goes by this text, and a spec of the metrics endpoint holds it, so an upgrade of controller-runtime that changes it fails
// that spec.
const authFailedMessage = "Authentication failed"

// WithBadTokenUnauthorized wraps the FilterProvider of the metrics server so that a token that the API server does not
// accept gets 401, as a request with no token does, and a line at verbosity 4. The filter takes the error that such a token
// comes back with for a failure of its own: it answers 500 and writes an ERROR line with a stack trace, as often as a pod
// that reaches the port sends one. A failure to ask the API server stays a 500 and an error.
func WithBadTokenUnauthorized(next func(*rest.Config, *http.Client) (metricsserver.Filter, error)) func(*rest.Config, *http.Client) (metricsserver.Filter, error) {
	return func(config *rest.Config, httpClient *http.Client) (metricsserver.Filter, error) {
		filter, err := next(config, httpClient)
		if err != nil {
			return nil, err
		}
		return func(log logr.Logger, handler http.Handler) (http.Handler, error) {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				// The one way to know which request a log call belongs to is a logger of the request, so the filter is
				// made again for each. That costs a closure: the authenticators and their cache are made by next above.
				rejected := false
				inner, err := filter(logr.New(&requestSink{log: log.WithCallDepth(2), rejected: &rejected}), handler)
				if err != nil {
					log.Error(err, "Making the metrics filter failed")
					http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
					return
				}
				inner.ServeHTTP(&unauthorizedWriter{ResponseWriter: w, rejected: &rejected}, req)
			}), nil
		}, nil
	}
}

// requestSink is the logger that one request gives the filter. It passes every call to the logger of the operator, except
// the error for a token that was not accepted, which it writes at verbosity 4 and notes in rejected, for the writer.
type requestSink struct {
	log      logr.Logger
	rejected *bool
}

func (s *requestSink) Init(logr.RuntimeInfo)                 {}
func (s *requestSink) Enabled(level int) bool                { return s.log.V(level).Enabled() }
func (s *requestSink) Info(level int, msg string, kv ...any) { s.log.V(level).Info(msg, kv...) }
func (s *requestSink) WithName(name string) logr.LogSink {
	return &requestSink{log: s.log.WithName(name), rejected: s.rejected}
}
func (s *requestSink) WithValues(kv ...any) logr.LogSink {
	return &requestSink{log: s.log.WithValues(kv...), rejected: s.rejected}
}

func (s *requestSink) Error(err error, msg string, kv ...any) {
	if msg == authFailedMessage && isTokenRejection(err) {
		*s.rejected = true
		s.log.V(4).Info(msg)
		return
	}
	s.log.Error(err, msg, kv...)
}

// unauthorizedWriter changes the 500 that the filter answers a rejected token with into the 401 of a request with no token.
type unauthorizedWriter struct {
	http.ResponseWriter
	rejected  *bool
	rewritten bool
}

func (w *unauthorizedWriter) WriteHeader(code int) {
	if code == http.StatusInternalServerError && *w.rejected {
		w.rewritten = true
		http.Error(w.ResponseWriter, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write drops the text that the filter writes after its 500.
func (w *unauthorizedWriter) Write(b []byte) (int, error) {
	if w.rewritten {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the writer below, for Flush.
func (w *unauthorizedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// isTokenRejection says whether err is what the authenticator makes of the API server's answer that a token is not valid.
// That answer reaches it as the text of the TokenReview, so the error has no type. A failure to ask has one: a network
// error, or an error status of the API server, as when the operator may not review tokens. A client that left while the
// review ran is not a failure of the operator either, and must not be a way to make it write errors.
func isTokenRejection(err error) bool {
	// The members of a union come first: errors.Is of an aggregate is true when any one member is the error, and a client
	// that left must not hide a failure that came with it.
	if union, ok := errors.AsType[utilerrors.Aggregate](err); ok {
		return !slices.ContainsFunc(union.Errors(), func(e error) bool { return !isTokenRejection(e) })
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	_, isStatus := errors.AsType[*apierrors.StatusError](err)
	_, isNetwork := errors.AsType[net.Error](err)
	return !isStatus && !isNetwork
}
