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
	"crypto/subtle"
	"net/http"
)

// bodyCap is comfortably above the admission review of any pod this operator makes, and well under controller-runtime's own limit
// for a request it reads at all.
const bodyCap = 2 * 1024 * 1024

// keyedHandler answers only a request whose path's key segment is the one that key currently returns, so that a caller has to
// know the key the webhook configuration holds to reach inner at all. It never reads the request of a caller it refuses: the
// key is read from the path before Body is touched. A key of the same length as the one wanted and still wrong is refused
// through subtle.ConstantTimeCompare, not a cheap byte-by-byte or prefix check; a key of a different length, or no key known
// yet, is refused the same way, since ConstantTimeCompare itself refuses two slices of different lengths without comparing
// their bytes.
type keyedHandler struct {
	// key is the key currently believed live, empty while none is known yet.
	key func() string
	// inner answers a request whose key was right.
	inner http.Handler
}

func (h *keyedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	want := h.key()
	got := r.PathValue("key")
	if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, bodyCap)
	h.inner.ServeHTTP(w, r)
}
