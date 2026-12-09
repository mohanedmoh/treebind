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
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
)

// recordingSink keeps what a logger was asked to write, as "error: message" and "V4: message", so that a test can
// say which calls the filter made and at which level.
type recordingSink struct {
	mu    sync.Mutex
	calls []string
}

func (s *recordingSink) Init(logr.RuntimeInfo)          {}
func (s *recordingSink) Enabled(int) bool               { return true }
func (s *recordingSink) WithName(string) logr.LogSink   { return s }
func (s *recordingSink) WithValues(...any) logr.LogSink { return s }

func (s *recordingSink) Info(level int, msg string, _ ...any) {
	s.record(fmt.Sprintf("V%d: %s", level, msg))
}

func (s *recordingSink) Error(_ error, msg string, _ ...any) {
	s.record("error: " + msg)
}

func (s *recordingSink) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

func (s *recordingSink) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}

func (s *recordingSink) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// The metrics endpoint is behind the filter of controller-runtime, which asks the API server about the token of each
// request. Every token that the API server does not accept comes back from the filter's authenticator as an error, so
// without the wrapper the filter answers a token that is wrong with 500 and an ERROR line with a stack trace, which any pod
// that reaches the port can make the operator write as often as it likes.
var _ = Describe("The metrics endpoint with the authentication of the operator", Ordered, ContinueOnFailure, func() {
	const (
		namespace  = "default"
		deniedName = "metrics-denied"
		allowName  = "metrics-allowed"
		roleName   = "metrics-auth-test-reader"
		okBody     = "the metrics"
	)

	ctx := context.Background()
	var (
		sink   *recordingSink
		server *httptest.Server
	)

	// serve builds the filter of the operator from a configuration and serves a handler behind it.
	serve := func(config *rest.Config) (*httptest.Server, *recordingSink) {
		GinkgoHelper()
		httpClient, err := rest.HTTPClientFor(config)
		Expect(err).NotTo(HaveOccurred())
		filter, err := WithBadTokenUnauthorized(filters.WithAuthenticationAndAuthorization)(config, httpClient)
		Expect(err).NotTo(HaveOccurred())
		recorded := &recordingSink{}
		handler, err := filter(logr.New(recorded), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, okBody)
		}))
		Expect(err).NotTo(HaveOccurred())
		return httptest.NewServer(handler), recorded
	}

	// get sends a request to the metrics path, with a bearer token if there is one, and returns the status and the body.
	get := func(server *httptest.Server, token string) (int, string) {
		GinkgoHelper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/metrics", nil)
		Expect(err).NotTo(HaveOccurred())
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := server.Client().Do(req)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, strings.TrimSpace(string(body))
	}

	// tokenOf asks the API server for a token of a service account.
	tokenOf := func(name string) string {
		GinkgoHelper()
		account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
		Expect(k8sClient.Create(ctx, account)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, account))).To(Succeed()) })
		request := &authenticationv1.TokenRequest{}
		Expect(k8sClient.SubResource("token").Create(ctx, account, request)).To(Succeed())
		Expect(request.Status.Token).NotTo(BeEmpty())
		return request.Status.Token
	}

	BeforeAll(func() {
		server, sink = serve(cfg)
		DeferCleanup(server.Close)
	})

	BeforeEach(func() { sink.reset() })

	It("answers a request with no token with 401 and writes no error", func() {
		status, body := get(server, "")
		Expect(status).To(Equal(http.StatusUnauthorized))
		Expect(body).To(Equal("Unauthorized"))
		Expect(sink.seen()).NotTo(ContainElement(HavePrefix("error")))
	})

	It("answers a token that the API server does not accept with 401, and says so at verbosity 4 and not as an error", func() {
		status, body := get(server, "not-a-token")
		Expect(status).To(Equal(http.StatusUnauthorized))
		Expect(body).To(Equal("Unauthorized"))
		Expect(sink.seen()).To(ContainElement("V4: Authentication failed"))
		Expect(sink.seen()).NotTo(ContainElement(HavePrefix("error")))
	})

	It("answers a token of the API server's own kind that it does not accept, a token that was signed by another key, with 401", func() {
		forged := "eyJhbGciOiJSUzI1NiIsImtpZCI6IngifQ.eyJpc3MiOiJrdWJlcm5ldGVzL3NlcnZpY2VhY2NvdW50In0.c2lnbmF0dXJl"
		status, _ := get(server, forged)
		Expect(status).To(Equal(http.StatusUnauthorized))
		Expect(sink.seen()).NotTo(ContainElement(HavePrefix("error")))
	})

	It("still answers a service account without the right to read /metrics with 403", func() {
		status, body := get(server, tokenOf(deniedName))
		Expect(status).To(Equal(http.StatusForbidden))
		Expect(body).To(ContainSubstring("Authorization denied"))
		Expect(sink.seen()).NotTo(ContainElement(HavePrefix("error")))
	})

	It("still lets a service account that may read /metrics through to the metrics", func() {
		role := &rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: roleName},
			Rules:      []rbacv1.PolicyRule{{NonResourceURLs: []string{"/metrics"}, Verbs: []string{verbGet}}},
		}
		binding := &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: roleName},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: roleName},
			Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: allowName, Namespace: namespace}},
		}
		Expect(k8sClient.Create(ctx, role)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, role))).To(Succeed()) })
		Expect(k8sClient.Create(ctx, binding)).To(Succeed())
		DeferCleanup(func() { Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, binding))).To(Succeed()) })

		status, body := get(server, tokenOf(allowName))
		Expect(status).To(Equal(http.StatusOK))
		Expect(body).To(Equal(okBody))
	})

	It("keeps a failure to ask the API server a 500 and an error, as there it is the operator that has the problem", func() {
		// A port that nothing listens on.
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		address := listener.Addr().String()
		Expect(listener.Close()).To(Succeed())
		unreachable := rest.CopyConfig(cfg)
		unreachable.Host = "https://" + address

		down, recorded := serve(unreachable)
		DeferCleanup(down.Close)
		status, _ := get(down, "not-a-token")
		Expect(status).To(Equal(http.StatusInternalServerError))
		Expect(recorded.seen()).To(ContainElement("error: Authentication failed"))
	})
})

func TestOnlyAnErrorWithoutATypeIsTheAnswerThatATokenIsNotValid(t *testing.T) {
	refused := &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "the error that a TokenReview of an invalid token is turned into", err: errors.New("invalid bearer token"), want: true},
		{name: "that error as the union of the authenticators gives it", err: utilerrors.NewAggregate([]error{errors.New("[invalid bearer token]")}), want: true},
		{name: "a refused connection", err: refused, want: false},
		{name: "a connection that failed inside the aggregate", err: utilerrors.NewAggregate([]error{refused}), want: false},
		{name: "the API server refusing the operator's own TokenReview", err: apierrors.NewForbidden(authenticationv1.Resource("tokenreviews"), "", errors.New("no")), want: false},
		{name: "the API server failing", err: apierrors.NewInternalError(errors.New("etcd")), want: false},
		{name: "a TokenReview that ran out of time", err: context.DeadlineExceeded, want: false},
		{name: "a client that left before the answer", err: context.Canceled, want: true},
		{name: "a client that left, beside a connection that failed, in the aggregate", want: false,
			err: utilerrors.NewAggregate([]error{context.Canceled, refused})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isTokenRejection(tt.err); got != tt.want {
				t.Errorf("isTokenRejection(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
