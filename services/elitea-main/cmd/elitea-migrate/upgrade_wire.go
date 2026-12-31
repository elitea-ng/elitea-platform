package main

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// upgradeEnv is what a part gets when it is made.
//
// A constructor does no I/O and demands no setting: a converted or a fresh
// deployment makes every part and uses almost none, with no admin DSN and no
// Kubernetes right. What a part needs is checked in its Probe (phase A), where
// a missing input is a refusal and nothing has changed yet.
type upgradeEnv struct {
	Lookup    func(string) (string, bool)
	Log       *slog.Logger
	Databases []upgrade.Database
	Bounds    upgrade.Bounds

	closers []func()
}

// OnClose registers what a part must close when the command ends.
func (e *upgradeEnv) OnClose(fn func()) { e.closers = append(e.closers, fn) }

func (e *upgradeEnv) close() {
	for i := len(e.closers) - 1; i >= 0; i-- {
		e.closers[i]()
	}
}

// upgradeFactories are the parts of the upgrade that other files make. Each part
// is written in a file of its own that sets its factory in init, so that parts
// are added without an edit of this file:
//
//	Mode       upgrade_mode.go        (this file set: work package 1)
//	Fence      upgrade_fence.go       (work package 2: fence_k8s.go, fence_engine.go, fence_process.go)
//	Opener     upgrade_fence.go       (work package 2; compose and native by 8)
//	DB         upgrade_dbcopy.go      (work package 3)
//	Surveyor   upgrade_survey.go      (work package 3, with the counts of work package 6)
//	Drain      upgrade_drain.go       (work package 4)
//	Converter  upgrade_convert.go     (work package 5)
//	Settings   upgrade_convert.go     (work package 5)
//	Exporter   upgrade_convert.go     (work package 5)
//	Stored     upgrade_stored.go      (work package 6)
//	Check      upgrade_selfcheck.go   (work package 9)
//	Cleaner    upgrade_cleanup.go     (work package 12)
//
// A part that has no factory is "not built into this binary": the command says
// so with exit 1 before it changes anything.
type upgradeFactories struct {
	Mode      func(*upgradeEnv) (upgrade.ModeDetector, error)
	Surveyor  func(*upgradeEnv) (upgrade.Surveyor, error)
	Fence     func(*upgradeEnv) (upgrade.Fence, error)
	DB        func(*upgradeEnv) (upgrade.DBCopier, error)
	Drain     func(*upgradeEnv) (upgrade.Drainer, error)
	Converter func(*upgradeEnv) (upgrade.Converter, error)
	Stored    func(*upgradeEnv) (upgrade.StoredObjects, error)
	Settings  func(*upgradeEnv) (upgrade.SettingsTranslator, error)
	Check     func(*upgradeEnv) (upgrade.SelfCheck, error)
	Opener    func(*upgradeEnv) (upgrade.Opener, error)
	Cleaner   func(*upgradeEnv) (upgrade.Cleaner, error)
	Exporter  func(*upgradeEnv) (upgrade.MappingExporter, error)
}

var factories upgradeFactories

// Parts that each command uses. A command makes only these.
var upgradePartsOf = map[string][]string{
	"upgrade":        {"mode", "surveyor", "fence", "db", "drain", "converter", "stored", "settings", "check", "opener"},
	"start":          {"opener"},
	"open":           {"opener", "drain"},
	"return":         {"fence", "db", "drain"},
	"watchdog":       {"fence", "db", "drain"},
	"cleanup":        {"cleaner"},
	"mapping-export": {"exporter"},
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// build makes one part when the command uses it and a factory exists.
func build[T any](env *upgradeEnv, need []string, part string, factory func(*upgradeEnv) (T, error), dst *T) error {
	if factory == nil || !contains(need, part) {
		return nil
	}
	v, err := factory(env)
	if err != nil {
		return fmt.Errorf("%s: %w", part, err)
	}
	*dst = v
	return nil
}

// buildDeps makes the parts that the command uses. A part with no factory stays
// nil and the orchestrator reports it as not wired.
func buildDeps(env *upgradeEnv, command string, store upgrade.StateStore) (upgrade.Deps, error) {
	need := upgradePartsOf[command]
	d := upgrade.Deps{Store: store, Databases: env.Databases, Bounds: env.Bounds, Log: env.Log}
	err := errors.Join(
		build(env, need, "mode", factories.Mode, &d.Mode),
		build(env, need, "surveyor", factories.Surveyor, &d.Surveyor),
		build(env, need, "fence", factories.Fence, &d.Fence),
		build(env, need, "db", factories.DB, &d.DB),
		build(env, need, "drain", factories.Drain, &d.Drain),
		build(env, need, "converter", factories.Converter, &d.Converter),
		build(env, need, "stored", factories.Stored, &d.Stored),
		build(env, need, "settings", factories.Settings, &d.Settings),
		build(env, need, "check", factories.Check, &d.Check),
		build(env, need, "opener", factories.Opener, &d.Opener),
		build(env, need, "cleaner", factories.Cleaner, &d.Cleaner),
		build(env, need, "exporter", factories.Exporter, &d.Exporter),
	)
	return d, err
}
