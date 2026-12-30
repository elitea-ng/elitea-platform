package upgrade

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	oldImage = "registry.example/elitea:old"
	newImage = "registry.example/elitea:new"
)

// startRelease is a release that was fenced: every Deployment runs the OLD
// image, at zero, and two ScaledObjects hold the pause. The new manifest names
// elitea-main and elitea-web in wave 0 and elitea-worker in wave 1.
func startRelease(t *testing.T) (*fakeAPI, *fence, Env, context.Context) {
	t.Helper()
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.scaled = map[string]*fScaled{
		"elitea-web":    {labels: inst("rel"), annot: map[string]string{}, target: "elitea-web"},
		"elitea-worker": {labels: inst("rel"), annot: map[string]string{}, target: "elitea-worker"},
	}
	for _, n := range []string{"elitea-main", "elitea-web", "elitea-worker", "elitea-scheduler", "elitea-pgbouncer"} {
		f.deployments[n].images = []string{oldImage}
	}
	cfg := f.cfg(srv, tok)
	cfg.OpenReplicas = map[string]int{"elitea-main": 2, "elitea-web": 1, "elitea-worker": 3}
	cfg.OpenWaves = map[string]int{"elitea-worker": 1}
	cfg.OpenImages = map[string]string{"elitea-main": newImage, "elitea-web": newImage, "elitea-worker": newImage}
	fe, _ := NewKubeFence(cfg)
	fe2 := fastFence(fe)
	env := fenceEnv(t, newMemLedger())
	ctx := tctx(t)
	require.NoError(t, fe2.Record(ctx, env))
	require.NoError(t, fe2.Stop(ctx, env, WaveOne))
	require.NoError(t, fe2.Stop(ctx, env, WaveTwo))
	require.Equal(t, "0", f.scaled["elitea-web"].annot[AnnotationKedaPause], "the fence holds the pause")
	return f, fe2, env, ctx
}

// applied is the sync: the Deployment carries the new image.
func (f *fakeAPI) applied(names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range names {
		f.deployments[n].images = []string{newImage}
	}
}

func (f *fakeAPI) paused(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.scaled[name].annot[AnnotationKedaPause]
	return ok
}

func TestStartBringsUpOnlyItsWaveAndLiftsOnlyItsPauses(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	f.applied("elitea-main", "elitea-web") // the worker has not been applied: wave 1 comes later

	require.NoError(t, fe.Start(ctx, env, 0))
	require.Equal(t, 2, f.replicas("elitea-main"))
	require.Equal(t, 1, f.replicas("elitea-web"))
	require.Equal(t, 0, f.replicas("elitea-worker"), "wave 0 starts nothing of wave 1")
	require.False(t, f.paused("elitea-web"), "the pause of a wave 0 ScaledObject is lifted")
	require.True(t, f.paused("elitea-worker"), "the pause of the worker waits for its own wave")
	require.Equal(t, 0, f.replicas("elitea-scheduler"), "a Deployment the start step does not name is left to the open step")

	f.applied("elitea-worker")
	require.NoError(t, fe.Start(ctx, env, 1))
	require.Equal(t, 3, f.replicas("elitea-worker"))
	require.False(t, f.paused("elitea-worker"))
}

func TestStartWaitsUntilTheDeploymentCarriesTheNewImage(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	go func() {
		time.Sleep(60 * time.Millisecond)
		f.applied("elitea-main", "elitea-web")
	}()
	require.NoError(t, fe.Start(ctx, env, 0))
	require.Equal(t, 2, f.replicas("elitea-main"))
	require.False(t, f.paused("elitea-web"))
}

func TestStartNamesTheDeploymentThatNeverGetsTheNewVersion(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	f.applied("elitea-main") // elitea-web stays old
	sctx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	err := fe.Start(sctx, env, 0)
	require.Error(t, err)
	require.ErrorContains(t, err, "elitea-web")
	require.ErrorContains(t, err, oldImage)
	require.ErrorContains(t, err, newImage)
	require.Equal(t, 0, f.replicas("elitea-main"), "nothing of the wave starts while one of it is old")
	require.True(t, f.paused("elitea-web"))
}

func TestStartIsSafeToRepeatAndNeverLowersARaisedCount(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	f.applied("elitea-main", "elitea-web")
	require.NoError(t, fe.Start(ctx, env, 0))
	// an autoscaler raised the web, then the step runs again after a crash
	f.mu.Lock()
	f.deployments["elitea-web"].replicas = 4
	f.mu.Unlock()
	require.NoError(t, fe.Start(ctx, env, 0))
	require.Equal(t, 4, f.replicas("elitea-web"))
	require.Equal(t, 2, f.replicas("elitea-main"))
	require.False(t, f.paused("elitea-web"))
}

func TestStartKeepsAPauseThatTheOperatorSetBeforeTheUpgrade(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.scaled = map[string]*fScaled{"elitea-web": {labels: inst("rel"), annot: map[string]string{AnnotationKedaPause: "1"}, target: "elitea-web"}}
	f.deployments["elitea-web"].images = []string{newImage}
	cfg := f.cfg(srv, tok)
	cfg.OpenReplicas = map[string]int{"elitea-web": 1}
	fe, _ := NewKubeFence(cfg)
	fx := fastFence(fe)
	env := fenceEnv(t, newMemLedger())
	ctx := tctx(t)
	require.NoError(t, fx.Record(ctx, env))
	require.NoError(t, fx.Stop(ctx, env, WaveOne))
	require.NoError(t, fx.Stop(ctx, env, WaveTwo))
	require.NoError(t, fx.Start(ctx, env, 0))
	require.Equal(t, "1", f.scaled["elitea-web"].annot[AnnotationKedaPause], "the saved value comes back, as the open step does")
}

func TestStartWithNoImageToCompareStartsWithoutWaiting(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	fe.p.(*kubePlatform).cfg.OpenImages = nil
	require.NoError(t, fe.Start(ctx, env, 0))
	require.Equal(t, 2, f.replicas("elitea-main"))
}

func TestOpenRefusesADeploymentOfTheOldVersionAndNamesIt(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	f.applied("elitea-main", "elitea-web") // the worker is still old
	err := fe.Open(ctx, env)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrRefused), "a refusal needs a person: %v", err)
	require.ErrorContains(t, err, "elitea-worker")
	require.NotContains(t, err.Error(), "elitea-main (")
	require.Equal(t, 0, f.replicas("elitea-main"), "nothing started")
	require.Equal(t, 0, f.replicas("elitea-worker"))
	require.True(t, f.paused("elitea-worker"))
	require.True(t, f.paused("elitea-web"))
}

func TestCheckVersionsChangesNothing(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	err := fe.CheckVersions(ctx, env)
	require.ErrorIs(t, err, ErrRefused)
	for _, n := range []string{"elitea-main", "elitea-web", "elitea-worker"} {
		require.ErrorContains(t, err, n)
	}
	f.applied("elitea-main", "elitea-web", "elitea-worker")
	require.NoError(t, fe.CheckVersions(ctx, env))
	require.Equal(t, 0, f.replicas("elitea-main"))
}

func TestOpenAfterTheStartStepsOpensEverything(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	f.applied("elitea-main", "elitea-web", "elitea-worker", "elitea-scheduler", "elitea-pgbouncer")
	require.NoError(t, fe.Start(ctx, env, 0))
	require.NoError(t, fe.Start(ctx, env, 1))
	require.NoError(t, fe.Open(ctx, env))
	require.Equal(t, 3, f.replicas("elitea-worker"))
	require.Equal(t, 1, f.replicas("elitea-scheduler"), "the open step starts what the waves did not")
	require.False(t, f.paused("elitea-web"))
}

func TestStartEnvIsRead(t *testing.T) {
	env := map[string]string{
		EnvOpenWaves:  `{"elitea-worker":1}`,
		EnvOpenImages: `{"elitea-main":"r/x:1"}`,
	}
	look := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	var cfg KubeConfig
	require.NoError(t, readStartEnv(look, &cfg))
	require.Equal(t, 1, cfg.OpenWaves["elitea-worker"])
	require.Equal(t, "r/x:1", cfg.OpenImages["elitea-main"])

	for k, v := range map[string]string{EnvOpenWaves: `{"a":-1}`, "waves-json": `[1]`, EnvOpenImages: `{"a":1}`} {
		bad := map[string]string{k: v}
		if k == "waves-json" {
			bad = map[string]string{EnvOpenWaves: v}
		}
		require.ErrorIs(t, readStartEnv(func(n string) (string, bool) { s, ok := bad[n]; return s, ok }, &KubeConfig{}), ErrUsage)
	}
	require.NoError(t, readStartEnv(func(string) (string, bool) { return "", false }, &KubeConfig{}), "both are optional")
}

func TestSameImageToleratesWhatAMirrorOrADigestChanges(t *testing.T) {
	const want = "registry.example/team/elitea:1.2.3"
	for have, same := range map[string]bool{
		want:                                    true,
		"mirror.internal:5000/elitea:1.2.3":     true,
		"mirror.internal/a/b/elitea:1.2.3":      true,
		"elitea:1.2.3":                          true,
		want + "@sha256:" + "ab12":              true,
		"mirror.internal/elitea:1.2.3@sha256:1": true,
		"registry.example/team/elitea:1.2.2":    false,
		"registry.example/team/other:1.2.3":     false,
		"registry.example/team/elitea":          false,
		"registry.example/team/elitea@sha256:1": false,
		"":                                      false,
	} {
		require.Equal(t, same, sameImage(have, want), have)
	}
	// A bare digest or an image without a tag in the manifest is compared as text only.
	require.True(t, sameImage("r/x@sha256:1", "r/x@sha256:1"))
	require.False(t, sameImage("m/x@sha256:1", "r/x@sha256:1"))
	require.False(t, sameImage("m/x:1", "r/x"))
}

func TestOpenAcceptsARewrittenImageAddress(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	for n, image := range map[string]string{
		"elitea-main":   "mirror.internal/elitea:new",
		"elitea-web":    newImage + "@sha256:abc",
		"elitea-worker": "elitea:new",
	} {
		f.deployments[n].images = []string{image}
	}
	require.NoError(t, fe.CheckVersions(ctx, env))
	require.NoError(t, fe.Open(ctx, env))
	require.Equal(t, 2, f.replicas("elitea-main"))
}

func TestTheRefusalNamesTheValueAndTheCommandByHand(t *testing.T) {
	_, fe, env, ctx := startRelease(t)
	err := fe.CheckVersions(ctx, env)
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorContains(t, err, "upgrade.verifyImages")
	require.ErrorContains(t, err, "kubectl")
	require.ErrorContains(t, err, "upgrade-open-by-hand")
	require.ErrorContains(t, err, "app.kubernetes.io/instance=rel")
	require.ErrorContains(t, err, "kubectl set env --local -f - "+EnvVerifyImages+"=false")
}

func TestWithTheCheckOffNothingIsComparedAndOneWarningIsLogged(t *testing.T) {
	f, fe, env, ctx := startRelease(t)
	fe.p.(*kubePlatform).cfg.SkipImageCheck = true
	var out strings.Builder
	env.Log = slog.New(slog.NewTextHandler(&out, nil))
	require.NoError(t, fe.CheckVersions(ctx, env))
	require.Equal(t, 1, strings.Count(out.String(), "level=WARN"), "one warning for the check: %s", out.String())
	require.Contains(t, out.String(), "upgrade.verifyImages")
	require.NoError(t, fe.Start(ctx, env, 0), "a Deployment of an unknown image does not make the step wait")
	require.Equal(t, 2, f.replicas("elitea-main"))
	require.NoError(t, fe.Open(ctx, env))
	require.Equal(t, 3, f.replicas("elitea-worker"))
}

func TestVerifyImagesEnvIsRead(t *testing.T) {
	read := func(v string, set bool) (KubeConfig, error) {
		var cfg KubeConfig
		err := readStartEnv(func(n string) (string, bool) { return v, set && n == EnvVerifyImages }, &cfg)
		return cfg, err
	}
	cfg, err := read("", false)
	require.NoError(t, err)
	require.False(t, cfg.SkipImageCheck, "the check is on by default")
	cfg, err = read("false", true)
	require.NoError(t, err)
	require.True(t, cfg.SkipImageCheck)
	cfg, err = read("true", true)
	require.NoError(t, err)
	require.False(t, cfg.SkipImageCheck)
	_, err = read("maybe", true)
	require.ErrorIs(t, err, ErrUsage)
}
