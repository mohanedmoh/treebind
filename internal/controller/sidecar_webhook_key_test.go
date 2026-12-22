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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// erroringBody is an io.ReadCloser whose Read always fails, so a test can tell whether a handler read it at all.
type erroringBody struct{}

func (erroringBody) Read([]byte) (int, error) { return 0, errors.New("the body was read") }
func (erroringBody) Close() error             { return nil }

const testKey = "51d4b057fd5a700487081943b48d303e692092eb720fbf8970231d8fbe3f2423"

// keyedTestRequest builds the request a Go 1.22+ ServeMux would hand a handler registered at SidecarWebhookPath+"/{key}", for the
// given key segment, with a body that fails if read.
func keyedTestRequest(key string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, SidecarWebhookPath+"/"+key, nil)
	req.Body = erroringBody{}
	req.SetPathValue("key", key)
	return req
}

func TestTheKeyedHandlerRefusesTheWrongKeyWithoutReadingTheBody(t *testing.T) {
	inner := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("the inner handler was called for a key that should have been refused")
	})
	// Same length as testKey, so the refusal is not a cheap length check standing in for the comparison.
	wrong := testKey[:63] + "e"
	h := &keyedHandler{key: func() string { return testKey }, inner: inner}
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, keyedTestRequest(wrong))

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

// A bare "/mutate-pods", and one with no key segment at all, never reach this handler: Go's ServeMux does not match
// SidecarWebhookPath+"/{key}" against a request with an empty or missing final segment, so there is nothing for keyedHandler
// itself to refuse there (confirmed against net/http's own ServeMux, not asserted again here).

func TestTheKeyedHandlerRefusesEveryKeyWhileNoneIsKnownYet(t *testing.T) {
	inner := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("the inner handler was called before a key was known")
	})
	h := &keyedHandler{key: func() string { return "" }, inner: inner}
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, keyedTestRequest(testKey))

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestTheKeyedHandlerPassesTheRightKeyThrough(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	h := &keyedHandler{key: func() string { return testKey }, inner: inner}
	rec := httptest.NewRecorder()
	req := keyedTestRequest(testKey)
	req.Body = http.NoBody

	h.ServeHTTP(rec, req)

	if !called {
		t.Errorf("the inner handler was not called for the right key")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestTheKeyedHandlerCapsWhatItReads(t *testing.T) {
	var readErr error
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	})
	h := &keyedHandler{key: func() string { return testKey }, inner: inner}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, SidecarWebhookPath+"/"+testKey, io.LimitReader(onesReader{}, bodyCap+1))
	req.SetPathValue("key", testKey)

	h.ServeHTTP(rec, req)

	if readErr == nil {
		t.Errorf("the inner handler read the whole body with no error, want the cap of %d bytes enforced", bodyCap)
	}
}

// onesReader never ends on its own; io.LimitReader bounds how much a test reads from it.
type onesReader struct{}

func (onesReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 1
	}
	return len(p), nil
}
