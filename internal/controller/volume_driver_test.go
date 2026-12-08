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
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	treebindv1alpha1 "github.com/mohanedmoh/treebind/api/v1alpha1"
)

// The names of the objects of the tests of the driver.
const (
	boundVolume   = "pvc-0b5e"
	ebsInTree     = "awsElasticBlockStore"
	provisioner   = "example.com/provisioner"
	staticClass   = "local-storage"
	missingObject = "gone"
	volumeHandle  = "vol-0b5e"
	nfsKind       = "nfs"
)

// volumeOf is a PersistentVolume of the name with the source and the annotations.
func volumeOf(name string, source corev1.PersistentVolumeSource, annotations map[string]string) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: annotations},
		Spec:       corev1.PersistentVolumeSpec{PersistentVolumeSource: source},
	}
}

func TestDriverOfVolume(t *testing.T) {
	csi := corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: csiDriver, VolumeHandle: volumeHandle}}
	nfs := corev1.PersistentVolumeSource{NFS: &corev1.NFSVolumeSource{Server: "nfs.example.org", Path: "/exports"}}
	ebs := corev1.PersistentVolumeSource{AWSElasticBlockStore: &corev1.AWSElasticBlockStoreVolumeSource{VolumeID: volumeHandle}}
	migrated := map[string]string{migratedToAnnotation: csiDriver}
	tests := []struct {
		name   string
		volume *corev1.PersistentVolume
		want   string
	}{
		{"a CSI volume", volumeOf(boundVolume, csi, nil), csiDriver},
		{"an NFS volume of the plugin built into Kubernetes", volumeOf(boundVolume, nfs, nil), nfsKind},
		{"a hostPath volume", volumeOf(boundVolume, corev1.PersistentVolumeSource{
			HostPath: &corev1.HostPathVolumeSource{Path: "/data"},
		}, nil), "hostPath"},
		{"a local volume", volumeOf(boundVolume, corev1.PersistentVolumeSource{
			Local: &corev1.LocalVolumeSource{Path: "/mnt/disks/ssd1"},
		}, nil), "local"},
		{"an in-tree volume that is not migrated", volumeOf(boundVolume, ebs, nil), ebsInTree},
		{"an in-tree volume that is migrated to a CSI driver", volumeOf(boundVolume, ebs, migrated), csiDriver},
		{"a CSI volume names its own driver whatever the annotation says", volumeOf(boundVolume, csi, map[string]string{
			migratedToAnnotation: "other.csi.example.org",
		}), csiDriver},
		{"an annotation that is not a driver name", volumeOf(boundVolume, ebs, map[string]string{
			migratedToAnnotation: "not a driver",
		}), ebsInTree},
		{"an annotation too long for the CRD", volumeOf(boundVolume, ebs, map[string]string{
			migratedToAnnotation: strings.Repeat("a", 64),
		}), ebsInTree},
		{"no source", volumeOf(boundVolume, corev1.PersistentVolumeSource{}, nil), ""},
		{"two sources, which Kubernetes does not take", volumeOf(boundVolume, corev1.PersistentVolumeSource{
			NFS: nfs.NFS, AWSElasticBlockStore: ebs.AWSElasticBlockStore,
		}, nil), ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := driverOfVolume(test.volume); got != test.want {
				t.Errorf("driverOfVolume() = %q, want %q", got, test.want)
			}
		})
	}
}

// Every source of a PersistentVolume, those that a later release of Kubernetes adds too, is named by its JSON field, and
// the name fits the CRD.
func TestSourceKindNamesEverySource(t *testing.T) {
	sourceType := reflect.TypeFor[corev1.PersistentVolumeSource]()
	if sourceType.NumField() < 20 {
		t.Fatalf("PersistentVolumeSource has %d fields; the test does not see the sources", sourceType.NumField())
	}
	for i := range sourceType.NumField() {
		field := sourceType.Field(i)
		want, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		t.Run(want, func(t *testing.T) {
			if field.Type.Kind() != reflect.Pointer {
				t.Fatalf("the field %s is not a pointer, and sourceKind passes it over", field.Name)
			}
			var source corev1.PersistentVolumeSource
			reflect.ValueOf(&source).Elem().Field(i).Set(reflect.New(field.Type.Elem()))

			got := sourceKind(source)

			if got != want {
				t.Errorf("sourceKind() = %q, want %q", got, want)
			}
			if driverName(got) != got {
				t.Errorf("the CRD would not take the kind %q as a driver", got)
			}
		})
	}
}

func TestDriverName(t *testing.T) {
	prefix := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 61)
	longest := prefix + "/" + strings.Repeat("b", 63)
	tests := map[string]bool{
		csiDriver:                      true,
		provisioner:                    true,
		"kubernetes.io/aws-ebs":        true,
		"Example.com/Provisioner":      true,
		"hostPath":                     true,
		longest:                        true,
		longest + "b":                  false,
		"a" + longest:                  false,
		"":                             false,
		"two/slashes/here":             false,
		"with space":                   false,
		strings.Repeat("a", 64):        false,
		"example.com/" + "-not-a-name": false,
	}
	for name, takes := range tests {
		want := ""
		if takes {
			want = name
		}
		if got := driverName(name); got != want {
			t.Errorf("driverName(%q) = %q, want %q", name, got, want)
		}
	}
}

// driverReads is a reader of PersistentVolumes and StorageClasses that counts its calls, and fails them with err when it
// is set.
type driverReads struct {
	client.WithWatch
	mu      sync.Mutex
	volumes int
	classes int
	err     error
}

func newDriverReads(objects ...client.Object) *driverReads {
	reads := &driverReads{}
	reads.WithWatch = interceptor.NewClient(fake.NewClientBuilder().WithObjects(objects...).Build(), interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object,
			opts ...client.GetOption) error {
			reads.mu.Lock()
			defer reads.mu.Unlock()
			switch obj.(type) {
			case *corev1.PersistentVolume:
				reads.volumes++
			case *storagev1.StorageClass:
				reads.classes++
			}
			if reads.err != nil {
				return reads.err
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	return reads
}

// calls returns the number of reads of PersistentVolumes and of StorageClasses, and sets them back to zero.
func (r *driverReads) calls() (volumes, classes int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	volumes, classes = r.volumes, r.classes
	r.volumes, r.classes = 0, 0
	return volumes, classes
}

// boundTo is a claim that was read and is bound to the volume.
func boundTo(volume string) claimVerdict {
	claim := claimWith(corev1.ReadWriteOnce)
	claim.phase, claim.volumeName = corev1.ClaimBound, volume
	return claim
}

// pendingOf is a claim that was read, is not bound yet and names the class.
func pendingOf(class *string) claimVerdict {
	claim := claimWith(corev1.ReadWriteOnce)
	claim.phase, claim.storageClassName = corev1.ClaimPending, class
	return claim
}

// driverTest is a reconciler whose reader holds a CSI volume, an in-tree volume, a class of a provisioner and a class of
// volumes made by hand, and whose clock moves only when the test moves it.
type driverTest struct {
	reconciler *TreebindReconciler
	reads      *driverReads
	now        time.Time
}

func newDriverTest() *driverTest {
	test := &driverTest{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	test.reads = newDriverReads(
		volumeOf(boundVolume, corev1.PersistentVolumeSource{
			CSI: &corev1.CSIPersistentVolumeSource{Driver: csiDriver, VolumeHandle: volumeHandle},
		}, nil),
		volumeOf("pv-nfs", corev1.PersistentVolumeSource{NFS: &corev1.NFSVolumeSource{Server: "nfs.example.org", Path: "/"}}, nil),
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: storageClass}, Provisioner: provisioner},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: staticClass}, Provisioner: noProvisioner},
	)
	test.reconciler = &TreebindReconciler{APIReader: test.reads, now: func() time.Time { return test.now }}
	return test
}

// read returns the driver of the claim, and fails the test when it is not want or when the reads were not as many as
// the test says.
func (d *driverTest) read(t *testing.T, claim claimVerdict, want driverVerdict, volumes, classes int) {
	t.Helper()
	if got := d.reconciler.readDriver(context.Background(), claim); got != want {
		t.Errorf("readDriver() = %+v, want %+v", got, want)
	}
	if gotVolumes, gotClasses := d.reads.calls(); gotVolumes != volumes || gotClasses != classes {
		t.Errorf("read %d PersistentVolumes and %d StorageClasses, want %d and %d",
			gotVolumes, gotClasses, volumes, classes)
	}
}

func TestReadDriverOfTheClaim(t *testing.T) {
	none := driverVerdict{known: true}
	lost := claimWith(corev1.ReadWriteOnce)
	lost.phase, lost.storageClassName, lost.volumeName = corev1.ClaimLost, new(storageClass), boundVolume
	boundWithoutVolume := boundTo("")
	boundWithoutVolume.storageClassName = new(storageClass)
	tests := []struct {
		name             string
		claim            claimVerdict
		want             driverVerdict
		volumes, classes int
	}{
		{"a bound claim names the driver of its volume", boundTo(boundVolume), driverVerdict{csiDriver, true}, 1, 0},
		{"an in-tree volume names its kind", boundTo("pv-nfs"), driverVerdict{nfsKind, true}, 1, 0},
		{"a pending claim names the provisioner of its class", pendingOf(new(storageClass)),
			driverVerdict{provisioner, true}, 0, 1},
		{"a claim whose status has no phase yet is pending", func() claimVerdict {
			claim := pendingOf(new(storageClass))
			claim.phase = ""
			return claim
		}(), driverVerdict{provisioner, true}, 0, 1},
		{"a class of volumes made by hand names none", pendingOf(new(staticClass)), none, 0, 1},
		{"a pending claim that names no class names none", pendingOf(nil), none, 0, 0},
		{"a pending claim of the class \"\" names none", pendingOf(new("")), none, 0, 0},
		{"a claim whose volume is lost names none", lost, none, 0, 0},
		{"a bound claim that names no volume names none", boundWithoutVolume, none, 0, 0},
		{"a volume that is not there names none", boundTo(missingObject), none, 1, 0},
		{"a class that is not there names none", pendingOf(new(missingObject)), none, 0, 1},
		{"a claim that is not there says nothing", claimVerdict{name: volumeClaim, read: true}, driverVerdict{}, 0, 0},
		{"a claim that was not read says nothing", claimVerdict{name: volumeClaim}, driverVerdict{}, 0, 0},
		{"a claim that could not be read says nothing", claimVerdict{
			name: volumeClaim, read: true, found: true, phase: corev1.ClaimBound, volumeName: boundVolume,
			err: errors.New("timeout"),
		}, driverVerdict{}, 0, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			newDriverTest().read(t, test.claim, test.want, test.volumes, test.classes)
		})
	}
}

// A volume and a class are read once and then remembered, so that a pass of a claim that stays as it is makes no call
// more than the read of the claim. The source of a volume cannot change, and its driver is remembered for longer.
func TestReadDriverRemembersWhatItRead(t *testing.T) {
	test := newDriverTest()
	bound, pending := boundTo(boundVolume), pendingOf(new(storageClass))
	test.read(t, bound, driverVerdict{csiDriver, true}, 1, 0)
	test.read(t, pending, driverVerdict{provisioner, true}, 0, 1)

	test.now = test.now.Add(classDriverTTL - time.Second)
	test.read(t, bound, driverVerdict{csiDriver, true}, 0, 0)
	test.read(t, pending, driverVerdict{provisioner, true}, 0, 0)

	test.now = test.now.Add(2 * time.Second)
	test.read(t, pending, driverVerdict{provisioner, true}, 0, 1)
	test.read(t, bound, driverVerdict{csiDriver, true}, 0, 0)

	test.now = test.now.Add(volumeDriverTTL)
	test.read(t, bound, driverVerdict{csiDriver, true}, 1, 0)
}

// A missing object is remembered for missingTTL alone: a claim that names a class that is not there costs a read a
// minute, and a class or a volume that is made later names its driver after that.
func TestReadDriverAsksAgainForAMissingObject(t *testing.T) {
	test := newDriverTest()
	for _, claim := range []claimVerdict{pendingOf(new(missingObject)), boundTo(missingObject)} {
		volumes, classes := 0, 1
		if claim.phase == corev1.ClaimBound {
			volumes, classes = 1, 0
		}
		test.read(t, claim, driverVerdict{known: true}, volumes, classes)
		test.now = test.now.Add(missingTTL - time.Second)
		test.read(t, claim, driverVerdict{known: true}, 0, 0)
		test.now = test.now.Add(2 * time.Second)
		test.read(t, claim, driverVerdict{known: true}, volumes, classes)
	}
}

// A claim that is seen Lost forgets the driver of its volume, which may be made again under its name, of another driver.
func TestReadDriverForgetsTheVolumeOfALostClaim(t *testing.T) {
	test := newDriverTest()
	bound := boundTo(boundVolume)
	test.read(t, bound, driverVerdict{csiDriver, true}, 1, 0)
	test.read(t, bound, driverVerdict{csiDriver, true}, 0, 0)
	lost := bound
	lost.phase = corev1.ClaimLost
	test.read(t, lost, driverVerdict{known: true}, 0, 0)
	test.read(t, bound, driverVerdict{csiDriver, true}, 1, 0)
}

// Without the optional role every read is forbidden. The driver is left out, and the operator asks for no volume and no
// class until driverReadBackoff has passed, whichever Treebind asks.
func TestReadDriverWaitsAfterAReadThatIsForbidden(t *testing.T) {
	test := newDriverTest()
	test.reads.err = apierrors.NewForbidden(corev1.Resource("persistentvolumes"), boundVolume, errors.New("no rule"))
	none := driverVerdict{known: true}

	test.read(t, boundTo(boundVolume), none, 1, 0)
	test.read(t, boundTo(boundVolume), none, 0, 0)
	test.read(t, boundTo("pv-nfs"), none, 0, 0)
	test.read(t, pendingOf(new(storageClass)), none, 0, 0)

	test.now = test.now.Add(driverReadBackoff - time.Second)
	test.read(t, boundTo(boundVolume), none, 0, 0)

	test.now = test.now.Add(time.Second)
	test.read(t, pendingOf(new(storageClass)), none, 0, 1)
	test.read(t, boundTo(boundVolume), none, 0, 0)

	test.reads.err = nil
	test.now = test.now.Add(driverReadBackoff)
	test.read(t, boundTo(boundVolume), driverVerdict{csiDriver, true}, 1, 0)
}

// A read that fails for another cause says nothing, and is made again at the next pass.
func TestReadDriverSaysNothingAfterAnotherFailure(t *testing.T) {
	test := newDriverTest()
	test.reads.err = apierrors.NewTooManyRequests("slow down", 1)

	test.read(t, boundTo(boundVolume), driverVerdict{}, 1, 0)
	test.read(t, pendingOf(new(storageClass)), driverVerdict{}, 0, 1)

	test.reads.err = nil
	test.read(t, boundTo(boundVolume), driverVerdict{csiDriver, true}, 1, 0)
}

// The caches are made once, and passes that run at once may share them.
func TestReadDriverFromPassesAtOnce(t *testing.T) {
	test := newDriverTest()
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			if got := test.reconciler.readDriver(context.Background(), boundTo(boundVolume)); got.name != csiDriver {
				t.Errorf("readDriver() = %+v, want %s", got, csiDriver)
			}
		})
	}
	wait.Wait()
}

func TestVolumeStatusOfTheDriver(t *testing.T) {
	written := &treebindv1alpha1.VolumeStatus{
		AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, Driver: csiDriver,
	}
	tests := []struct {
		name    string
		claim   claimVerdict
		driver  driverVerdict
		before  *treebindv1alpha1.VolumeStatus
		want    string
		changed bool
	}{
		{"a driver that was read", claimWith(corev1.ReadWriteOnce), driverVerdict{csiDriver, true}, nil, csiDriver, true},
		{"the same driver", claimWith(corev1.ReadWriteOnce), driverVerdict{csiDriver, true}, written, csiDriver, false},
		{"another driver", claimWith(corev1.ReadWriteOnce), driverVerdict{nfsKind, true}, written, nfsKind, true},
		{"no driver, as without the role", claimWith(corev1.ReadWriteOnce), driverVerdict{known: true}, written, "",
			true},
		{"a read that says nothing keeps the driver", claimWith(corev1.ReadWriteOnce), driverVerdict{}, written,
			csiDriver, false},
		{"a read that says nothing gives none where there was none", claimWith(corev1.ReadWriteOnce), driverVerdict{},
			nil, "", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var before *treebindv1alpha1.VolumeStatus
			if test.before != nil {
				before = test.before.DeepCopy()
			}
			status := &treebindv1alpha1.TreebindStatus{Volume: before}

			changed := setVolumeStatus(status, test.claim, test.driver)

			if changed != test.changed {
				t.Errorf("setVolumeStatus() = %t, want %t", changed, test.changed)
			}
			if status.Volume == nil || status.Volume.Driver != test.want {
				t.Errorf("status.volume is %+v, want the driver %q", status.Volume, test.want)
			}
		})
	}
	status := &treebindv1alpha1.TreebindStatus{Volume: written.DeepCopy()}
	if !setVolumeStatus(status, claimVerdict{name: volumeClaim, read: true}, driverVerdict{csiDriver, true}) ||
		status.Volume != nil {
		t.Errorf("a claim that is gone left status.volume %+v", status.Volume)
	}
}
