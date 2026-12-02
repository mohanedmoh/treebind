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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// The sync container mounts the claim at spec.target.mountPath. The claim holds what the application and the repository
// wrote, so a mountPath on or above a directory of the agent image would put their files in the place of the agent's
// binary (/ko-app), of Git and its helpers (/usr), of the certificate authorities and the mounted credentials (/etc), and
// the sync container would run or trust them.
var _ = Describe("The mountPath of a Treebind", func() {
	ctx := context.Background()

	DescribeTable("is refused on or above a directory of the agent image",
		func(mountPath string) {
			tb := newTreebind("mount-path-refused")
			tb.Spec.Target.MountPath = mountPath
			err := k8sClient.Create(ctx, tb)
			if err == nil {
				Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
			}
			Expect(err).To(HaveOccurred(), "the mountPath %q was accepted", mountPath)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err).To(MatchError(ContainSubstring("spec.target.mountPath")))
		},
		Entry("the root", "/"),
		Entry("the agent's binary", "/ko-app"),
		Entry("Git and ssh", "/usr"),
		Entry("the helpers of Git", "/usr/libexec/git-core"),
		Entry("the programs", "/bin"),
		Entry("the libraries", "/lib"),
		Entry("the configuration of the image", "/etc"),
		Entry("the certificate authorities", "/etc/ssl/certs"),
		Entry("the credentials that the operator mounts", "/etc/treebind"),
		Entry("the devices", "/dev"),
		Entry("the run directory", "/var/run"),
		Entry("a directory above the run directory", "/var"),
		Entry("a path that the kubelet cleans into a refused one", "//usr"),
		Entry("a path with a dot segment that the kubelet cleans into a refused one", "/./etc"),
	)

	DescribeTable("is accepted elsewhere",
		func(mountPath string) {
			tb := newTreebind("mount-path-accepted")
			tb.Spec.Target.MountPath = mountPath
			Expect(k8sClient.Create(ctx, tb)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tb)).To(Succeed())
		},
		Entry("the default", "/work"),
		Entry("the default with a slash at the end", "/work/"),
		Entry("a directory of an application", "/var/lib/grafana"),
		Entry("a name that only starts like a directory of the image", "/etcd-data"),
		Entry("a nested directory", "/data/grafana"),
	)
})
