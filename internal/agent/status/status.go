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

// Package status serves the agent's report to the operator. The agent holds no
// Kubernetes credentials, so this endpoint is how its state reaches the status of
// a Treebind: the operator polls it and writes what it reads.
//
// The endpoint is read-only and answers only a caller whose bearer token the
// Verifier accepts. The report is a contract with the operator (docs/adr/0011):
// within a Version fields are only added, and a reader ignores the ones it does
// not know.
package status

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/treebind/treebind/internal/agent/preflight"
	"github.com/treebind/treebind/internal/agent/webhook"
)

const (
	// Version is the version of the report format. It changes only when a field is
	// removed or changes its meaning.
	Version = 1

	// Path is the path of the report.
	Path = "/status"

	// WebhookPath is where the operator posts a delivery of the webhook of the Git host to the agent of the Treebind that takes one
	// (docs/adr/0087). It is for the same caller as Path, with the same token, and is not there when the agent takes no webhook.
	WebhookPath = "/v1/webhook"

	// MaxDeliveryBytes is the most that a delivery may be. A larger one is refused, whatever it is.
	MaxDeliveryBytes = 1 << 20

	// MaxInFlight bounds the tokens being verified and the reports being written
	// at once, so that a burst cannot grow the agent's memory without limit. A
	// request without a well-formed token is refused before it takes a slot. The
	// bound is not a defence against a flood: it holds only while verifying a
	// token is quick, which the Verifier has to see to, and keeping strangers away
	// from the port is the job of a NetworkPolicy.
	MaxInFlight = 32
)

// Report is what the agent tells the operator about itself.
type Report struct {
	// Version is the version of the format, Version.
	Version int `json:"version"`
	// Treebind names the Treebind the agent works for, so that a reader can tell
	// that it reached the agent it meant to.
	Treebind Treebind `json:"treebind"`
	// StartedAt is when the agent process started.
	StartedAt time.Time `json:"startedAt"`
	// TemplateHash is the hash of the pod template that the agent runs in, as the operator gave it to the agent, which says
	// which spec the report is of. It is absent for an agent that was started without one.
	TemplateHash string `json:"templateHash,omitempty"`
	// Time is when the report was made, by the agent's clock.
	Time time.Time `json:"time"`
	// CheckedAt is when the checks last finished. It is absent until they first
	// have, and then Checks is empty because they are still to run, not because
	// nothing failed. A reader can also tell from it how old the results are.
	CheckedAt time.Time `json:"checkedAt,omitzero"`
	// Checks are the results of the preflight checks, in the order they ran.
	Checks []Check `json:"checks"`
	// LastSynced is the commit at which the agent last saw the checkout and the branch of the repository agree, and when
	// and by which step it first saw them agree at that commit: a step that finds them agreeing at the same commit again
	// changes nothing. It is absent until a step has, since the agent started, and a step that fails afterwards leaves it as
	// it is: a failure says nothing about the commit that the two last agreed on.
	LastSynced LastSynced `json:"lastSynced,omitzero"`
	// LeftOut is the changed files that are not committed for a reason that the configuration does not give, as one entry
	// for each reason that has any. It is absent until a scan has looked, and for a Treebind that only pulls, and empty,
	// not absent, when a scan has looked and nothing is left out. It names no file: the log and the Commit check do.
	LeftOut []LeftOut `json:"leftOut,omitzero"`
	// Reachability says whether the Git host answered, as a check named CheckReachability: passed with
	// ReasonReachable when the last call to the host that said anything of it got an answer, or failed and a probe then
	// opened a connection to the host, and failed with the cause that the probe found when it could not. It is absent
	// until a call to the host since the agent started has said anything of it, and after a probe that could not tell
	// (docs/adr/0058). It is a field of its own and not one of Checks, because it is no step of the sync: an operator of
	// an earlier release makes Synced False from every check that failed.
	Reachability *Check `json:"reachability,omitempty"`
	// FSType is the type of the file system of the volume, as the mount table of the agent shows it, such as ext4, xfs,
	// nfs4 or fuse.sshfs: that of the mount that the Mount check found to hold the mount path. Nothing else of the mount
	// is reported, neither its source, which can name a storage server, nor its options. It is absent until the check has
	// found the path on a mounted volume, and from an agent of an earlier release, which does not say (docs/adr/0066).
	FSType string `json:"fsType,omitempty"`
	// Volume says what the agent measured of the claim, so that the operator can say that it is filling up (docs/adr/0074). It
	// is absent until the agent has measured, when the file system of the claim does not say its size, and from an agent of an
	// earlier release.
	Volume *Volume `json:"volume,omitempty"`
	// Probe says what the agent measured of the volume at its start: symlinks, the executable bit, case, the events of its
	// own writes, and whether the events cover the writes of the other clients (docs/adr/0078). It is absent until the volume
	// checks have passed, when they did not measure it, and from an agent of an earlier release. The operator does not read it.
	Probe *Probe `json:"probe,omitempty"`
	// LocalChanges says how the agent finds the files that change on the volume, for a Treebind that syncs in both
	// directions once it scans (docs/adr/0079). It is absent otherwise, and from an agent of an earlier release.
	LocalChanges *LocalChanges `json:"localChanges,omitempty"`
	// Hook says how the last run of the hooks that follow a pull went, as a check named CheckHook, for a Treebind that calls its
	// application after a pull (docs/adr/0094). It is absent otherwise, until the agent has looked whether a run is owed, and from an
	// agent of an earlier release. It is a field of its own and not one of Checks for the reason that Reachability is: a hook that
	// fails is no failure of the sync.
	Hook *Hook `json:"hook,omitempty"`
	// PullFloorSeconds is the floor under the pull interval that the agent holds its pulls to, in seconds, as the operator
	// gave it and as the agent reads it when the report is made: zero says that it has none. It is absent for an agent that
	// is given no floor to read, such as one of an earlier release or one in a pod that does not mount it (docs/adr/0091).
	PullFloorSeconds *int64 `json:"pullFloorSeconds,omitempty"`
}

// CheckHook is the name of the check of the report's Hook.
const CheckHook = "Hook"

// Hook is how the last run of the hooks that follow a pull went. It failed until a run goes well, and is tried again until then.
type Hook struct {
	Check
	// Answer is what the application said when it refused the call, at most 1 KiB of printable characters. It is text that somebody
	// else wrote, for a person who looks for the cause, and does not go into the status of the Treebind.
	Answer string `json:"answer,omitempty"`
}

// Which writes of the volume the file events of the sync pod cover, the values of LocalChanges.FileEvents.
const (
	EventsAll          = "All"
	EventsThisNodeOnly = "ThisNodeOnly"
	EventsNone         = "None"
)

// LocalChanges is how the files that change on the volume are found: how long the agent waits at most between two looks,
// and which writes the file events cover, All, ThisNodeOnly or None. The names are API in the sense of docs/adr/0004.
type LocalChanges struct {
	ScanIntervalSeconds int64  `json:"scanIntervalSeconds"`
	FileEvents          string `json:"fileEvents"`
}

// Probe is what the agent measured of its volume. Symlinks, ExecutableBit and OwnEvents are yes, no or unknown, Case is folds,
// keeps or unknown, and OtherClientsEvents is complete, thisNodeOnly or unknown. They are API in the sense of docs/adr/0004.
type Probe struct {
	Symlinks           string `json:"symlinks"`
	ExecutableBit      string `json:"executableBit"`
	Case               string `json:"case"`
	OwnEvents          string `json:"ownEvents"`
	OtherClientsEvents string `json:"otherClientsEvents"`
}

// ProbeFrom is the probe as the report has it, and nil for no probe.
func ProbeFrom(probe *preflight.Probe) *Probe {
	if probe == nil {
		return nil
	}
	return &Probe{
		Symlinks: string(probe.Symlinks), ExecutableBit: string(probe.ExecutableBit), Case: string(probe.Case),
		OwnEvents: string(probe.OwnEvents), OtherClientsEvents: string(probe.OtherClientsEvents),
	}
}

// Volume is what the agent measured of the volume of the claim at the last pull.
type Volume struct {
	// SizeBytes is the size of the file system and FreeBytes what is free of it for a user who is not root, as statfs says.
	SizeBytes int64 `json:"sizeBytes"`
	FreeBytes int64 `json:"freeBytes"`
	// GitDirBytes is the size of the objects of the Git directory of the agent, which is the history and only grows. It is absent
	// until the agent has read them.
	GitDirBytes int64 `json:"gitDirBytes,omitempty"`
}

// CheckReachability is the name of the check of the report's Reachability.
const CheckReachability = "Reachability"

// The reasons of a LeftOut. They are API in the sense of docs/adr/0004: the operator matches on them.
const (
	// LeftOutDatabaseInUse is a SQLite database that has been in use, with changes that are not committed, for some
	// minutes (docs/adr/0052).
	LeftOutDatabaseInUse = "DatabaseInUse"
	// LeftOutSecret is a file that holds what looks like a secret that the committed version of the file does not hold
	// (docs/adr/0055).
	LeftOutSecret = "SecretFound"
	// LeftOutLarge is a file that is larger than the limit of spec.commit.largeFiles (docs/adr/0073).
	LeftOutLarge = "FileTooLarge"
	// LeftOutUnreadable is a file that the agent may not read.
	LeftOutUnreadable = "FileUnreadable"
	// LeftOutBlocked is a file that took the name of a directory in which the repository holds a file that is not synced.
	LeftOutBlocked = "FileBlocked"
)

// LeftOut is how many changed files are left out of the commits for one reason.
type LeftOut struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// The steps that a LastSynced is by. They are API in the sense of docs/adr/0004: the operator matches on them.
const (
	// ByPull is a pull that found the checkout at the tip of the branch, or brought it there.
	ByPull = "Pull"
	// ByPush is a push that brought the branch to the commit of the checkout.
	ByPush = "Push"
)

// LastSynced is the step that first saw the checkout and the branch of the repository at the same commit, the last that
// they were seen to agree at.
type LastSynced struct {
	// Commit is the full id of the commit of the repository. For a directory of the repository (spec.repository.path) it
	// is the repository's commit whose directory the checkout holds, and never the checkout's own snapshot of it, which
	// the repository does not have (docs/adr/0036).
	Commit string `json:"commit"`
	// Time is when the step ended, by the agent's clock: when the agent first saw the two agree at Commit.
	Time time.Time `json:"time"`
	// By is the step: ByPull or ByPush.
	By string `json:"by"`
}

// Treebind is the namespace and name of a Treebind.
type Treebind struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// Check is the result of one preflight check, with the names, outcomes and
// reasons of docs/adr/0009. The message holds no credential.
type Check struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message"`
	// Since is when the check began to fail with its reason, by the agent's clock: the time of the first of the results of the
	// check that have all failed with that reason, one after another, up to this one. It is absent for a check that did not fail,
	// and from an agent of an earlier release. The operator measures it against the Time of the report, so that a step that puts
	// itself right does not show as failed at once (docs/adr/0090).
	Since time.Time `json:"since,omitzero"`
}

// Verifier decides whether a bearer token may read the report.
type Verifier interface {
	// Verify returns nil when the token is accepted. The error is for the
	// agent's own use and is never sent to the caller.
	Verify(token string) error
}

// Handler serves the report at Path.
type Handler struct {
	// Rejected, when set, is called with the reason each time a caller is
	// refused. The reason never reaches the caller, so this is how the agent
	// learns that the operator's token stopped being accepted. Anyone who can
	// reach the port can cause refusals, and the reason can carry text taken from
	// the token, so log it rarely and quoted. It is called from several
	// goroutines at once.
	Rejected func(reason error)

	// Webhook, when it is set, takes the deliveries of the webhook that the operator posts at WebhookPath, and says what each is or why
	// it was not taken. It is called from several goroutines at once, and sets nothing of the report. With none, the path is not found.
	Webhook func(Delivery) (webhook.Kind, error)

	source   func() Report
	verifier Verifier
	now      func() time.Time
	inFlight chan struct{}
}

// Delivery is a delivery of the webhook of the Git host as the operator forwards it: the headers that the host sent that the check of
// its signature and the event need, and the body, exactly as they came.
type Delivery struct {
	Header http.Header
	Body   []byte
}

// errNoBearerToken is the reason for refusing a request that carries no single,
// well-formed bearer token.
var errNoBearerToken = errors.New("the request has no single well-formed bearer token")

// NewHandler returns a handler that serves what source returns to callers the
// verifier accepts. It panics without a source or a verifier, at start and not
// at the first request. Both are called from several goroutines at once, and
// source has to return a report that nothing changes afterwards.
func NewHandler(source func() Report, verifier Verifier) *Handler {
	if source == nil || verifier == nil {
		panic("status: NewHandler needs a source and a verifier")
	}
	return &Handler{
		source:   source,
		verifier: verifier,
		now:      time.Now,
		inFlight: make(chan struct{}, MaxInFlight),
	}
}

// ServeHTTP answers a GET or HEAD at Path from an accepted caller with the
// report. A caller that is not accepted learns nothing but that: the answer is
// the same whether the token is missing, malformed, expired or signed by someone
// else. Any other path is not found, for anyone.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// No answer of this endpoint may be stored, whatever it says.
	w.Header().Set("Cache-Control", noStore)

	// The path is compared as it was sent. Nothing is cleaned, decoded or
	// redirected, so "//status" and "/%73tatus" are other paths.
	path := r.URL.EscapedPath()
	if path != Path && (path != WebhookPath || h.Webhook == nil) {
		http.NotFound(w, r)
		return
	}

	token, ok := bearerToken(r)
	if !ok {
		h.refuse(w, errNoBearerToken)
		return
	}

	select {
	case h.inFlight <- struct{}{}:
		defer func() { <-h.inFlight }()
	default:
		w.Header().Set("Retry-After", "1")
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}

	if reason := h.verifier.Verify(token); reason != nil {
		h.refuse(w, reason)
		return
	}
	if path == WebhookPath {
		h.serveDelivery(w, r)
		return
	}
	if !readOnlyMethod(w, r) {
		return
	}

	report := h.source()
	report.Version = Version
	report.StartedAt = report.StartedAt.UTC()
	report.Time = h.now().UTC()
	if report.Checks == nil {
		report.Checks = []Check{}
	}
	body, err := json.Marshal(report)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

// serveDelivery gives the delivery of a caller that is accepted to the webhook function, and answers what it says: 202 for a push,
// which is a pull asked for, 200 for the ping of a host that is told the webhook is there, 204 for an event that starts nothing, 401
// for a signature that is not right, 503 for an agent that does not sync, and 500 for what is wrong with the secret. What a failure
// says never has a path of the pod in it.
func (h *Handler) serveDelivery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxDeliveryBytes))
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			http.Error(w, "the delivery is too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "the delivery could not be read", http.StatusBadRequest)
		return
	}
	// The token of the operator is the operator's: the function is given what the Git host sent and the operator forwarded.
	header := r.Header.Clone()
	header.Del("Authorization")
	kind, err := h.Webhook(Delivery{Header: header, Body: body})
	switch {
	case err == nil && kind == webhook.Push:
		http.Error(w, "a pull is asked for", http.StatusAccepted)
	case err == nil:
		http.Error(w, "the webhook is there", http.StatusOK)
	case errors.Is(err, webhook.ErrSignature):
		http.Error(w, "the signature is not right", http.StatusUnauthorized)
	case errors.Is(err, webhook.ErrIgnored):
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, webhook.ErrStandby):
		w.Header().Set("Retry-After", "30")
		http.Error(w, "the agent is not syncing", http.StatusServiceUnavailable)
	case errors.Is(err, webhook.ErrNotTaken):
		http.NotFound(w, r)
	default:
		http.Error(w, "the secret of the webhook cannot be used", http.StatusInternalServerError)
	}
}

// refuse answers a caller that is not accepted and tells the agent why.
func (h *Handler) refuse(w http.ResponseWriter, reason error) {
	if h.Rejected != nil {
		h.Rejected(reason)
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// readOnlyMethod reports whether the request is a GET or a HEAD, and answers 405
// when it is not.
func readOnlyMethod(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

// bearerToken returns the token of an "Authorization: Bearer <token>" header. A
// request with no such header, with several, or with anything else in it has
// none.
func bearerToken(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, found := strings.Cut(values[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}

// ChecksFrom turns the results of the preflight checks into the checks of a
// report. It is the one place where the two meet.
func ChecksFrom(results []preflight.Result) []Check {
	checks := make([]Check, 0, len(results))
	for _, result := range results {
		checks = append(checks, Check{
			Name:    result.Check,
			Outcome: string(result.Outcome),
			Reason:  result.Reason,
			Message: result.Message,
		})
	}
	return checks
}

// Server returns an HTTP server for the endpoint with limits that suit a small
// read-only answer: a caller that sends slowly, holds a connection open or sends
// large headers is cut off.
func Server(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
}
