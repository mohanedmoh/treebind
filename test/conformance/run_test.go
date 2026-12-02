//go:build conformance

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

package conformance

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"

	"github.com/mohanedmoh/treebind/test/conformance/checks"
	"github.com/mohanedmoh/treebind/test/conformance/facts"
	"github.com/mohanedmoh/treebind/test/conformance/report"
	"github.com/mohanedmoh/treebind/test/utils"
)

// What the run makes in the cluster, by name. The namespace and the remote's are the run's own, and the objects in them are named
// as a person who reads a kubectl listing can tell them: nothing else of the cluster has these names in them.
const (
	claimName  = "conformance-data"
	appPodName = "conformance-app"
	appLabel   = "conformance-app"
	// treebindName is the Treebind of the run, and its sync pod is named for it by the operator.
	treebindName = "conformance"
	syncPodName  = treebindName + "-sync-0"
	// subPath is a directory of the claim that the Treebind syncs and the pod of the application mounts, as an application does
	// (docs/git-directory.md).
	subPath  = "dashboards"
	appMount = "/data"

	operatorNamespace  = "treebind-system"
	operatorDeployment = "treebind-controller-manager"
	treebindCRD        = "treebinds.treebind.example.org"

	// The remote of hack/dev-ssh.sh: its Deployment and Service, the bare repository that it makes and the branch of it.
	remoteDeployment = "git-remote-ssh"
	remoteRepository = "/srv/sample.git"
	remoteClone      = "/tmp/seed"
	branch           = "main"

	seedFile    = "hello.txt"
	seedContent = "hello"
)

// classInfo is what the StorageClass says of itself.
type classInfo struct {
	provisioner, bindingMode, reclaimPolicy string
}

// runState is what one run knows: what it was asked, what it found in the cluster, what it made, and how its checks ended. The
// report is made from it, also when the run ended early, so it holds what is known at each step as it comes.
type runState struct {
	started time.Time
	config  facts.Config
	// id is the random part of the names of the namespaces of the run.
	id string

	mu        sync.Mutex
	recorder  *report.Recorder
	header    report.Report
	class     classInfo
	nodeNames []string
	// namespace is the namespace of the run, and remoteNamespace the one of its remote. They are set when the namespace is made, so
	// that what is set is what the cleanup removes.
	namespace, remoteNamespace string
	// volumeName is the PersistentVolume that the claim was bound to, and volumePolicy its reclaim policy, which is empty when the run
	// could not read the volume. The policy of the volume is what decides whether it goes with the claim, and a class can say
	// another: a volume that an administrator made has its own.
	volumeName, volumePolicy string
	measures                 []report.Measure
	problem                  string
	left                     []string
	cleanedUp                bool
}

// run is the one run of the process. Its configuration is the default until setup has read what the person asked, so that what
// is scaled before that is not made nothing.
var run = &runState{started: time.Now(), config: facts.Config{TimeoutScale: 1}, header: report.Report{Scope: checks.Scope}}

// remote is the ssh remote of the run, and repository the bare repository on it that the Treebind follows. They are valid once
// the namespace of the remote is set.
func (s *runState) repository(ctx context.Context) utils.Repository {
	remote := utils.Remote{Namespace: s.remoteNamespace, Deployment: remoteDeployment, Context: ctx}
	return utils.Repository{Remote: remote, Path: remoteRepository, Branch: branch, Clone: remoteClone}
}

// remoteHost is the name that the Treebind reaches the remote by, which a report does not carry. It is the Service in its namespace
// with .svc, which the search list of every pod completes with the domain of its cluster, so the suite does not have to know it.
func (s *runState) remoteHost() string {
	return remoteDeployment + "." + s.remoteNamespace + ".svc"
}

// step says what the run does, in the output of the run and in the log of the spec. A person who runs the suite sees it as it goes,
// as the run takes minutes and the checks that end are what the report is made of at the end.
func step(text string) {
	By(text)
	progress("%s", text)
}

// progress prints a line of the run with the time since it began.
func progress(format string, args ...any) {
	elapsed := time.Since(run.started).Round(time.Second)
	_, _ = fmt.Fprintf(os.Stdout, "[%3.0fs] %s\n", elapsed.Seconds(), fmt.Sprintf(format, args...))
}

// stop says why the run did not run to the end. The first cause is the one that counts: what comes after is a result of it.
func (s *runState) stop(problem string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.problem == "" {
		s.problem = problem
	}
}

// measure records something that the run took, and replaces what it recorded under the name before.
func (s *runState) measure(name, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.measures = slices.DeleteFunc(s.measures, func(m report.Measure) bool { return m.Name == name })
	s.measures = append(s.measures, report.Measure{Name: name, Value: value})
}

// leave says what the run made and did not remove.
func (s *runState) leave(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.left = append(s.left, what)
}

// snapshot is the report of the run as it stands.
func (s *runState) snapshot() report.Report {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.header
	r.Date = s.started.UTC()
	r.Duration = time.Since(s.started)
	r.Namespace = s.namespace
	r.Problem = s.problem
	r.Measures = slices.Clone(s.measures)
	r.Left = slices.Clone(s.left)
	r.Hide = slices.Clone(s.nodeNames)
	if s.remoteNamespace != "" {
		r.Hide = append(r.Hide, s.remoteHost())
	}
	if s.recorder != nil {
		r.Checks = s.recorder.Checks()
		if unrun := s.recorder.Unrun(); len(unrun) > 0 && r.Problem == "" {
			r.Problem = "the run ended before these checks ran: " + strings.Join(unrun, ", ")
		}
	}
	return r
}
