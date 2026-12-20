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

package status

import "net/http"

const (
	// HealthPath answers whether the agent is alive: its loop has beaten within what it promised
	// (docs/adr/0030). The kubelet restarts a pod that does not answer it.
	HealthPath = "/healthz"
	// ReadyPath answers whether the agent is ready: it has synced.
	ReadyPath = "/readyz"
)

// Routes returns the handler of everything the agent serves: the report at Path
// and the deliveries of a webhook at WebhookPath for a caller with a token, and the two probe paths for the kubelet, which cannot
// present one. The probes follow the two functions: alive for HealthPath and ready
// for ReadyPath, and neither depends on the other. A probe says "ok" or "ready", or
// "not alive" or "not ready", and nothing else, so it tells a stranger nothing the
// kubelet's own view of the pod does not. Any other path is not found, and the path
// is compared as it was sent, with nothing cleaned, decoded or redirected.
func Routes(report http.Handler, ready, alive func() bool) http.Handler {
	if report == nil || ready == nil || alive == nil {
		panic("status: Routes needs a report handler, a readiness function and a liveness function")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case Path, WebhookPath:
			// The handler says that the second is not found when the agent takes no webhook.
			report.ServeHTTP(w, r)
		case HealthPath:
			probe(w, r, alive(), "ok", "not alive")
		case ReadyPath:
			probe(w, r, ready(), "ready", "not ready")
		default:
			w.Header().Set("Cache-Control", noStore)
			http.NotFound(w, r)
		}
	})
}

// noStore keeps every answer of the endpoint out of caches.
const noStore = "no-store"

// probe answers a probe request with the word when the probe passes and with 503 and
// the failure word when it does not.
func probe(w http.ResponseWriter, r *http.Request, passes bool, word, failure string) {
	w.Header().Set("Cache-Control", noStore)
	if !readOnlyMethod(w, r) {
		return
	}
	if !passes {
		http.Error(w, failure, http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(word + "\n"))
	}
}
