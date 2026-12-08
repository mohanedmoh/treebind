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
	"reflect"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validate/content"
	"k8s.io/apimachinery/pkg/util/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

// The driver of the volume of a claim is the one thing that status.volume copies from a PersistentVolume or a
// StorageClass, which are objects of the cluster (docs/adr/0065). The operator reads them with the optional role of
// docs/rbac.md, by get alone and with no informer, and remembers what it read, so that a pass of a Treebind whose claim
// stays bound makes no call more than the read of the claim. Without the role the driver is left out, and the operator
// asks again only after driverReadBackoff.

const (
	// noProvisioner is the provisioner of a StorageClass whose volumes are made by hand. It names no driver.
	noProvisioner = "kubernetes.io/no-provisioner"
	// migratedToAnnotation is the annotation in which the controller of the volumes names the CSI driver that serves a
	// volume of a plugin that is built into Kubernetes, once CSI migration is on for that plugin. It sets it on a volume
	// that such a plugin provisioned, and takes it away when the migration is turned off.
	migratedToAnnotation = "pv.kubernetes.io/migrated-to"
	// driverCacheSize is the most PersistentVolumes, and the most StorageClasses, whose driver the operator remembers.
	driverCacheSize = 4096
	// volumeDriverTTL is how long the driver of a PersistentVolume is remembered. The source of a volume cannot change,
	// and a change of the annotation of CSI migration shows within it. A volume that is deleted and made again under
	// the same name, of another driver, can show the driver of the old one for as long, unless a pass sees its claim
	// Lost in between, which forgets it.
	volumeDriverTTL = time.Hour
	// classDriverTTL is how long the provisioner of a StorageClass is remembered. It cannot change either, but a class
	// can be deleted and made again under the same name.
	classDriverTTL = 5 * time.Minute
	// missingTTL is how long the operator remembers that a PersistentVolume or a StorageClass is not there, so that a
	// claim that names a class that is not there costs a read a minute and not one at every pass.
	missingTTL = time.Minute
	// driverReadBackoff is how long the operator waits, after it was told that it may not read a PersistentVolume or a
	// StorageClass, before it asks for one again.
	driverReadBackoff = 5 * time.Minute
)

// driverVerdict is what the reads of the driver of the volume of a claim found.
type driverVerdict struct {
	// name is the driver, empty when none is known.
	name string
	// known says that the reads say anything of the driver. A read that failed for another cause than a missing right or
	// a missing object says nothing, and leaves the driver of status.volume as it was.
	known bool
}

// volumeDrivers is what the reconciler remembers of the drivers of volumes. Its zero value is ready for use, as in a
// reconciler that a test makes, and passes that run at once may share it.
type volumeDrivers struct {
	once sync.Once
	// volumes maps the name of a PersistentVolume to its driver, and classes the name of a StorageClass to the driver of
	// its provisioner.
	volumes, classes *cache.LRUExpireCache

	mu sync.Mutex
	// forbiddenUntil is when the operator asks again for a PersistentVolume or a StorageClass after it was told that it
	// may not read one. It is one time for both, as the role is one for both.
	forbiddenUntil time.Time
}

// clockFunc is the clock of the caches of volumeDrivers.
type clockFunc func() time.Time

func (f clockFunc) Now() time.Time { return f() }

// remember makes the caches, once, with the clock.
func (d *volumeDrivers) remember(clock func() time.Time) {
	d.once.Do(func() {
		d.volumes = cache.NewLRUExpireCacheWithClock(driverCacheSize, clockFunc(clock))
		d.classes = cache.NewLRUExpireCacheWithClock(driverCacheSize, clockFunc(clock))
	})
}

// forbidden says whether the operator waits, at now, after it was told that it may not read the objects.
func (d *volumeDrivers) forbidden(now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return now.Before(d.forbiddenUntil)
}

// forbid makes the operator wait until the time before it asks again.
func (d *volumeDrivers) forbid(until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.forbiddenUntil = until
}

// readDriver returns the driver of the volume of the claim, for status.volume. A claim that is Bound names its
// PersistentVolume, which says the driver, and a claim that is Pending names its storage class, whose provisioner will
// make the volume. A claim whose volume is lost, a claim that names no class or the class "", and a class of
// kubernetes.io/no-provisioner name no driver. A claim that was not read, could not be read or is not there says
// nothing of it.
func (r *TreebindReconciler) readDriver(ctx context.Context, claim claimVerdict) driverVerdict {
	if !claim.read || claim.err != nil || !claim.found {
		return driverVerdict{}
	}
	r.drivers.remember(r.clock)
	switch {
	case claim.phase == corev1.ClaimLost:
		// The volume of a lost claim may be made again under its name, of another driver.
		if claim.volumeName != "" {
			r.drivers.volumes.Remove(claim.volumeName)
		}
		return driverVerdict{known: true}
	case claim.phase == corev1.ClaimBound && claim.volumeName != "":
		return r.volumeDriver(ctx, claim.volumeName)
	case claim.phase == corev1.ClaimBound:
		return driverVerdict{known: true}
	case claim.storageClassName != nil && *claim.storageClassName != "":
		return r.classDriver(ctx, *claim.storageClassName)
	}
	return driverVerdict{known: true}
}

// volumeDriver returns the driver of the PersistentVolume of the name, as it was read before or from a read of it.
func (r *TreebindReconciler) volumeDriver(ctx context.Context, name string) driverVerdict {
	if driver, found := r.drivers.volumes.Get(name); found {
		return driverVerdict{name: driver.(string), known: true}
	}
	volume := &corev1.PersistentVolume{}
	if verdict, read, missing := r.getForDriver(ctx, "PersistentVolume", name, volume); !read {
		if missing {
			r.drivers.volumes.Add(name, "", missingTTL)
		}
		return verdict
	}
	driver := driverOfVolume(volume)
	r.drivers.volumes.Add(name, driver, volumeDriverTTL)
	return driverVerdict{name: driver, known: true}
}

// classDriver returns the driver of the provisioner of the StorageClass of the name, as it was read before or from a
// read of it.
func (r *TreebindReconciler) classDriver(ctx context.Context, name string) driverVerdict {
	if driver, found := r.drivers.classes.Get(name); found {
		return driverVerdict{name: driver.(string), known: true}
	}
	class := &storagev1.StorageClass{}
	if verdict, read, missing := r.getForDriver(ctx, "StorageClass", name, class); !read {
		if missing {
			r.drivers.classes.Add(name, "", missingTTL)
		}
		return verdict
	}
	driver := ""
	if class.Provisioner != noProvisioner {
		driver = driverName(class.Provisioner)
	}
	r.drivers.classes.Add(name, driver, classDriverTTL)
	return driverVerdict{name: driver, known: true}
}

// getForDriver gets the PersistentVolume or the StorageClass of the name into the object, from the API server, and says
// whether it was read. When it was not, the verdict says what that tells of the driver. A right that the operator does
// not have, which the optional role gives, means no driver, and the operator asks for neither kind again until
// driverReadBackoff has passed: it is the usual case, so it is no failure, and it is logged only at a higher level. A
// missing object means no driver too, and missing says so, for the caller to remember. Any other failure says nothing,
// so that a failure of a moment does not take away what was found.
func (r *TreebindReconciler) getForDriver(
	ctx context.Context, kind, name string, object client.Object,
) (verdict driverVerdict, read, missing bool) {
	now := r.clock()
	if r.drivers.forbidden(now) {
		return driverVerdict{known: true}, false, false
	}
	err := r.APIReader.Get(ctx, client.ObjectKey{Name: name}, object)
	switch {
	case err == nil:
		return driverVerdict{}, true, false
	case apierrors.IsForbidden(err):
		r.drivers.forbid(now.Add(driverReadBackoff))
		logf.FromContext(ctx).V(1).Info("The operator may not read PersistentVolumes and StorageClasses, so "+
			"status.volume names no driver. It asks again after a while", "kind", kind, "name", name, "error", err.Error())
		return driverVerdict{known: true}, false, false
	case apierrors.IsNotFound(err):
		return driverVerdict{known: true}, false, true
	}
	logf.FromContext(ctx).V(1).Info("Could not read the driver of the volume of the claim", "kind", kind, "name", name,
		"error", err.Error())
	return driverVerdict{}, false, false
}

// driverOfVolume returns the driver of a PersistentVolume: its CSI driver, and for a volume of a plugin that is built
// into Kubernetes, the CSI driver that the controller of the volumes marked it as migrated to, or else the kind of the
// volume.
func driverOfVolume(volume *corev1.PersistentVolume) string {
	if csi := volume.Spec.CSI; csi != nil {
		return driverName(csi.Driver)
	}
	if migrated := driverName(volume.Annotations[migratedToAnnotation]); migrated != "" {
		return migrated
	}
	return driverName(sourceKind(volume.Spec.PersistentVolumeSource))
}

// sourceKind returns the kind of a source of a PersistentVolume, which is the name of its field that is set as JSON
// writes it, such as nfs, hostPath or local, and "" when no field or more than one is set. The fields are found by
// reflection, so that a source that a later release of Kubernetes adds needs no change here.
func sourceKind(source corev1.PersistentVolumeSource) string {
	value := reflect.ValueOf(source)
	kind := ""
	for i := range value.NumField() {
		field := value.Field(i)
		if field.Kind() != reflect.Pointer || field.IsNil() {
			continue
		}
		if kind != "" {
			return ""
		}
		kind, _, _ = strings.Cut(value.Type().Field(i).Tag.Get("json"), ",")
	}
	return kind
}

// driverName returns the name when it is one that the CRD takes as a driver, and "" otherwise. Kubernetes takes the
// provisioner of a StorageClass when it is a qualified name once in lower case, which is at most 317 characters long,
// and the CSI driver of a volume and the kinds of the sources are such names too. The annotation of CSI migration is
// not checked by Kubernetes, and a value of it that is not such a name names no driver, so that the status is not
// refused.
func driverName(name string) string {
	if len(content.IsLabelKey(strings.ToLower(name))) > 0 {
		return ""
	}
	return name
}
