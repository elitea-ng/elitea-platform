package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func quietVerifierLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The routine is registered under its id with its schedule and minimum
// interval, runs its pass on the routine's loop (the lease of the registry
// row) and stops when the context ends.
func TestSecurityChainVerifierRegistersAndRunsItsRoutine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan struct{}, 1)
	backend := &recordingRegistry{defs: make(chan routines.Definition, 4)}
	done := runSecurityChainVerifier(ctx, backend,
		func(context.Context) (bool, error) { return false, nil },
		func(context.Context) (securitysignal.ChainPass, error) {
			select {
			case ran <- struct{}{}:
			default:
			}
			return securitysignal.ChainPass{Checked: 3}, nil
		}, quietVerifierLogger())

	select {
	case <-ran:
	case <-time.After(10 * time.Second):
		t.Fatal("the verifier pass did not run")
	}
	def, ok := backend.definition()
	if !ok {
		t.Fatal("the loop did not register its routine")
	}
	if def.ID != "main.security_chain_verifier" || def.Owner != routines.OwnerMain ||
		def.DefaultSchedule != "15m" || def.MinInterval != time.Minute || def.Description == "" {
		t.Fatalf("registered %+v", def)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the verifier loop did not stop when its context ended")
	}
}

// recordingRegistry records the registered definition (defs is made by the
// test before the loop starts); the registry is otherwise down, so the loop
// runs on its local fallback.
type recordingRegistry struct {
	downRegistry
	defs chan routines.Definition
}

func (r *recordingRegistry) Register(ctx context.Context, defs ...routines.Definition) error {
	for _, d := range defs {
		select {
		case r.defs <- d:
		default:
		}
	}
	return r.downRegistry.Register(ctx, defs...)
}

func (r *recordingRegistry) definition() (routines.Definition, bool) {
	if !r.registered.Load() {
		return routines.Definition{}, false
	}
	select {
	case d := <-r.defs:
		return d, true
	default:
		return routines.Definition{}, false
	}
}

// In maintenance the pass is skipped; an unreadable switch is an error and
// skips it too; checks that could not run end the pass in OutcomeError; a
// pass that found breaks (and raised them) is OK.
func TestSecurityChainVerifierPassOutcomes(t *testing.T) {
	ctx := context.Background()
	logger := quietVerifierLogger()
	calls := 0
	pass := func(result securitysignal.ChainPass, err error) func(context.Context) (securitysignal.ChainPass, error) {
		return func(context.Context) (securitysignal.ChainPass, error) {
			calls++
			return result, err
		}
	}
	on := func(context.Context) (bool, error) { return true, nil }
	off := func(context.Context) (bool, error) { return false, nil }
	unreadable := func(context.Context) (bool, error) { return false, errors.New("config table down") }

	if outcome, err := securityChainVerifierPass(ctx, on, pass(securitysignal.ChainPass{}, nil), logger); outcome != routines.OutcomeMaintenance || err != nil || calls != 0 {
		t.Fatalf("maintenance: %q %v, %d passes", outcome, err, calls)
	}
	if outcome, err := securityChainVerifierPass(ctx, unreadable, pass(securitysignal.ChainPass{}, nil), logger); outcome != routines.OutcomeError || err == nil || calls != 0 {
		t.Fatalf("unreadable switch: %q %v, %d passes", outcome, err, calls)
	}
	if outcome, err := securityChainVerifierPass(ctx, off, pass(securitysignal.ChainPass{Checked: 4, Errors: 1}, nil), logger); outcome != routines.OutcomeError || !errors.Is(err, errChainChecksFailed) || calls != 1 {
		t.Fatalf("a check that could not run: %q %v", outcome, err)
	}
	if outcome, err := securityChainVerifierPass(ctx, off, pass(securitysignal.ChainPass{Checked: 4, Broken: 1, Raised: 1}, nil), logger); outcome != routines.OutcomeOK || err != nil {
		t.Fatalf("a raised break: %q %v", outcome, err)
	}
	if outcome, err := securityChainVerifierPass(ctx, off, pass(securitysignal.ChainPass{}, context.Canceled), logger); outcome != routines.OutcomeError || err == nil {
		t.Fatalf("an ended pass: %q %v", outcome, err)
	}
}

// Without a database or the signals nothing starts, and that is not an
// error.
func TestSecurityChainVerifierWithoutADatabase(t *testing.T) {
	stop, err := startSecurityChainVerifier(context.Background(), nil, nil, quietVerifierLogger())
	if err != nil || stop == nil {
		t.Fatalf("startSecurityChainVerifier(nil) = %v, stop nil %v", err, stop == nil)
	}
	stop()
	stop, err = startSecurityChainVerifier(context.Background(), &securitySignals{}, nil, quietVerifierLogger())
	if err != nil || stop == nil {
		t.Fatalf("startSecurityChainVerifier(no pool) = %v, stop nil %v", err, stop == nil)
	}
	stop()
}

// The composition root starts the verifier with its own context, the
// installed signals and the pool, and defers its stop so a running pass is
// joined before the pool closes.
func TestCompositionRootStartsTheSecurityChainVerifier(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	found, stopName, deferred := false, "", false
	ast.Inspect(file, func(node ast.Node) bool {
		if assign, ok := node.(*ast.AssignStmt); ok && len(assign.Lhs) == 2 && len(assign.Rhs) == 1 {
			if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
				if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "startSecurityChainVerifier" {
					if lhs, ok := assign.Lhs[0].(*ast.Ident); ok {
						stopName = lhs.Name
					}
				}
			}
		}
		if d, ok := node.(*ast.DeferStmt); ok && stopName != "" {
			if ident, ok := d.Call.Fun.(*ast.Ident); ok && ident.Name == stopName {
				deferred = true
			}
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		ident, ok := call.Fun.(*ast.Ident)
		if !ok || ident.Name != "startSecurityChainVerifier" || len(call.Args) != 4 {
			return true
		}
		first, ok := call.Args[0].(*ast.Ident)
		signals, isCall := call.Args[1].(*ast.CallExpr)
		pool, poolOK := call.Args[2].(*ast.Ident)
		if ok && first.Name == "ctx" && isCall && poolOK && pool.Name == "pool" {
			if sel, ok := signals.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Load" {
				found = true
			}
		}
		return true
	})
	if !found {
		t.Fatal("main.go does not call startSecurityChainVerifier(ctx, installedSecuritySignals.Load(), pool, logger)")
	}
	if stopName == "" || stopName == "_" || !deferred {
		t.Fatalf("main.go does not defer the verifier's stop (stop %q, deferred %v)", stopName, deferred)
	}
}
