package upgrade

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// The start step on Kubernetes (issue 4982).
//
// The fence holds every KEDA ScaledObject at zero with the pause annotation.
// Argo CD reports a ScaledObject with that annotation as Suspended (the health
// script of keda.sh/ScaledObject up to Argo CD 3.x), and it waits for Healthy
// before it goes to the next wave and before the PostSync hooks. So a pause
// that only the PostSync "open" step lifts is a pause that holds the sync, and
// the open step never starts. The chart therefore runs one "start" hook for
// each wave of the sync, in the order of the sync:
//
//	wave 0   every Deployment that the new manifest renders in wave 0 or
//	         earlier (elitea-main, the gateway, DeepWiki, Inventory, ...), and
//	         the pauses of their ScaledObjects;
//	wave 1   the worker, which needs elitea-main to run (it is ready only then).
//
// A start step waits until each of its Deployments carries the new image, then
// scales it to what the manifest renders, lifts the pause of its ScaledObjects
// and waits for ready. It starts nothing of another wave, so what it waits for
// never needs a server that a later wave starts. The PostSync "open" step stays
// the end: it starts what is left, puts the maintenance value back and records
// the end. Every call here is safe to repeat.

// waveTargets are the Deployments that the start step of this wave brings up:
// the ones that the new manifest names, with its wave and its replica count.
func (k *kubePlatform) waveTargets(wave int) []target {
	var out []target
	for name, n := range k.cfg.OpenReplicas {
		if k.cfg.OpenWaves[name] == wave {
			out = append(out, target{name, n})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// oldVersion says which image a Deployment still runs when its pod template
// does not carry the image of the new manifest. A Deployment that the manifest
// gives no image for (a store, a subchart, one this chart does not render) has
// nothing to compare and is never old. With the check off nothing is old.
func (k *kubePlatform) oldVersion(name string, d deployment) (string, bool) {
	want := k.cfg.OpenImages[name]
	if want == "" || k.cfg.SkipImageCheck {
		return "", false
	}
	var have []string
	for _, c := range d.Spec.Template.Spec.Containers {
		if sameImage(c.Image, want) {
			return "", false
		}
		have = append(have, c.Image)
	}
	return fmt.Sprintf("%s (runs %s, the new version is %s)", name, strings.Join(have, ", "), want), true
}

// sameImage says whether a running image is the image of the new manifest. The
// text is the same, or only what a registry mirror, a post-renderer or an admission
// webhook may change differs: the registry and the path in front of the last
// segment of the name, and a digest after the tag (repo:tag@sha256:...). The last
// segment of the name and the tag must be equal. An image without a tag, or a bare
// digest, cannot be compared and counts only when the text is equal.
func sameImage(have, want string) bool {
	if have == want {
		return true
	}
	hn, ht, ok := imageNameTag(have)
	if !ok {
		return false
	}
	wn, wt, ok := imageNameTag(want)
	return ok && hn == wn && ht == wt
}

// imageNameTag returns the last path segment of the name and the tag, without
// a digest. ok is false when there is no tag.
func imageNameTag(image string) (name, tag string, ok bool) {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	slash := strings.LastIndex(image, "/")
	segment := image[slash+1:]
	name, tag, ok = strings.Cut(segment, ":")
	if !ok || name == "" || tag == "" {
		return "", "", false
	}
	return name, tag, true
}

// warnNotChecked says once, in a step, that the images are not compared.
func (k *kubePlatform) warnNotChecked(ctx context.Context, env Env) {
	if k.cfg.SkipImageCheck && env.Log != nil {
		env.Log.WarnContext(ctx, "the images of the Deployments are not compared with the new manifest ("+EnvVerifyImages+"=false, upgrade.verifyImages): a Deployment of the old version can start on the converted database; the operator has checked that each Deployment shows the new release")
	}
}

// openByHandWithoutCheck is the command that starts the open step with the
// check off, for someone who cannot render the chart again at this moment.
func (k *kubePlatform) openByHandWithoutCheck() string {
	ns := ""
	if k.cfg.Namespace != "" {
		ns = " -n " + k.cfg.Namespace
	}
	return fmt.Sprintf("kubectl%[1]s create job upgrade-open-by-hand --from=$(kubectl%[1]s get cronjob -l app.kubernetes.io/instance=%[2]s,app.kubernetes.io/component=upgrade-open-by-hand -o name) --dry-run=client -o yaml | kubectl set env --local -f - %[3]s=false -o yaml | kubectl%[1]s apply -f -", ns, k.release, EnvVerifyImages)
}

// readDeployment reads one Deployment; found is false when it does not exist.
func (k *kubePlatform) readDeployment(ctx context.Context, name string) (d deployment, found bool, err error) {
	err = k.do(ctx, http.MethodGet, k.deploymentsPath()+"/"+url.PathEscape(name), nil, "", nil, &d)
	if isStatus(err, http.StatusNotFound) {
		return d, false, nil
	}
	if err != nil {
		return d, false, fmt.Errorf("read Deployment %s: %w", name, err)
	}
	return d, true, nil
}

// checkVersions refuses to go on while a Deployment that is to start still runs
// the old version. It names each one. A Deployment that does not exist, or that
// is to stay at zero, starts nothing.
func (k *kubePlatform) checkVersions(ctx context.Context, env Env, ts []target) error {
	var old []string
	for _, t := range ts {
		if t.want == 0 {
			continue
		}
		d, found, err := k.readDeployment(ctx, t.name)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if what, isOld := k.oldVersion(t.name, d); isOld {
			old = append(old, what)
		}
	}
	if len(old) > 0 {
		return Refusef("the platform stays closed: %s still carries the old version, and a server of the old version must never start on the converted database. "+
			"Let the new manifests be applied (Argo CD: sync the application; Helm: run the upgrade again), then run this step again. "+
			"If a registry mirror, a digest pin or an admission webhook changes the image address and each Deployment shows the new release, set upgrade.verifyImages to false and run the upgrade again; "+
			"or, without rendering the chart again, start the open step by hand with the check off: %s", strings.Join(old, "; "), k.openByHandWithoutCheck())
	}
	return nil
}

// CheckVersions is the check of the open step, made before it records anything.
func (k *kubePlatform) CheckVersions(ctx context.Context, env Env, saved []Item) error {
	if err := k.findRelease(ctx); err != nil {
		return err
	}
	k.warnNotChecked(ctx, env)
	return k.checkVersions(ctx, env, k.targets(saved))
}

// waitNewVersion waits until every target carries the new version.
func (k *kubePlatform) waitNewVersion(ctx context.Context, env Env, ts []target) error {
	k.warnNotChecked(ctx, env)
	var last []string
	logged := false
	for {
		var waiting []string
		for _, t := range ts {
			d, found, err := k.readDeployment(ctx, t.name)
			if err != nil {
				if ctx.Err() != nil && len(last) > 0 {
					return fmt.Errorf("the new version did not arrive: %s: %w", strings.Join(last, "; "), ctx.Err())
				}
				return err
			}
			if !found {
				waiting = append(waiting, t.name+" (does not exist yet)")
			} else if what, isOld := k.oldVersion(t.name, d); isOld {
				waiting = append(waiting, what)
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		last = waiting
		if !logged {
			env.Log.InfoContext(ctx, "waiting until the new manifests are applied", "waiting", strings.Join(waiting, "; "))
			logged = true
		}
		if err := k.sleep(ctx, k.poll); err != nil {
			return fmt.Errorf("the new version did not arrive: %s: %w", strings.Join(waiting, "; "), err)
		}
	}
}

// start brings up the Deployments of one wave and lifts the pauses of the
// ScaledObjects that scale them.
func (k *kubePlatform) start(ctx context.Context, env Env, saved []Item, wave int) error {
	if err := k.findRelease(ctx); err != nil {
		return err
	}
	if len(k.cfg.OpenReplicas) == 0 {
		env.Log.WarnContext(ctx, "the new manifest gave no replica counts: the start step has nothing to start; the open step starts the writers", "setting", EnvOpenReplicas)
		return nil
	}
	ts := k.waveTargets(wave)
	names := make([]string, 0, len(ts))
	for _, t := range ts {
		names = append(names, t.name)
	}
	env.Log.InfoContext(ctx, "start step", "wave", wave, "deployments", strings.Join(names, ","))
	if err := k.waitNewVersion(ctx, env, ts); err != nil {
		return err
	}
	// The workloads first, then the pauses, as the open step does. A Deployment
	// that already runs at the count or above it (an earlier try, or the sync
	// itself) is left as it is: an autoscaler may have raised it.
	var errs []error
	for _, t := range ts {
		if t.want == 0 {
			continue
		}
		d, found, err := k.readDeployment(ctx, t.name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !found || (d.Spec.Replicas != nil && *d.Spec.Replicas >= t.want) {
			continue
		}
		if err := k.scale(ctx, t.name, t.want); err != nil {
			errs = append(errs, fmt.Errorf("scale %s to %d: %w", t.name, t.want, err))
		}
	}
	if err := k.liftPauses(ctx, saved, wave); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if err := k.waitReady(ctx, ts); err != nil {
		return err
	}
	env.Log.InfoContext(ctx, "the servers of this wave are ready", "wave", wave, "deployments", len(ts))
	return nil
}

// liftPauses restores the saved pause of each ScaledObject whose target
// Deployment is started in this wave. A ScaledObject that scales a Deployment
// the manifest does not name is left for the open step.
func (k *kubePlatform) liftPauses(ctx context.Context, saved []Item, wave int) error {
	var sos list[scaledObject]
	if err := k.do(ctx, http.MethodGet, k.scaledObjectsPath(), k.selector(), "", nil, &sos); err != nil {
		if isStatus(err, http.StatusNotFound) {
			return nil // no KEDA in this cluster
		}
		return fmt.Errorf("list the ScaledObjects: %w", err)
	}
	targetOf := map[string]string{}
	for _, so := range sos.Items {
		targetOf[so.Metadata.Name] = so.Spec.ScaleTargetRef.Name
	}
	var errs []error
	for _, it := range saved {
		if it.Kind != kindScaledObject {
			continue
		}
		target, live := targetOf[it.Name]
		if !live {
			continue
		}
		if target == "" {
			target = it.Name
		}
		if _, named := k.cfg.OpenReplicas[target]; !named || k.cfg.OpenWaves[target] != wave {
			continue
		}
		if err := k.restore(ctx, it); err != nil {
			errs = append(errs, fmt.Errorf("lift the pause of %s: %w", it.Key, err))
		}
	}
	return errors.Join(errs...)
}
