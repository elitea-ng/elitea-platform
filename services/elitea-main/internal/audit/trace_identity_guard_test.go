package audit

import (
	"go/ast"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestAuditRowsReachTheTableThroughTheRecorderOrAReviewedInsert — ADR-0058
// E10.1, issue 2473.
//
// A row gets its trace identity in Recorder.Record (from the caller's span, or
// made up) and, as a backstop, from the BEFORE INSERT trigger of shared 0301.
// This guard keeps new writers on those paths:
//
//  1. every function outside this package that builds an audit.Event literal
//     must hand it to a Record call (or to WriteInTx, which gives the identity
//     the same way inside the caller's transaction): directly, through a same-package wrapper
//     that takes an audit.Event and calls Record, or by returning it from a
//     builder whose result a same-package Record call consumes;
//  2. a raw `INSERT INTO centry.audit_events` outside this package may appear
//     only in the reviewed writers below. Each writes an event type of the
//     vocabulary (checked here too), and its rows get their ids from the
//     trigger.
//
// Both halves refuse to pass vacuously: the known sites must be found.
func TestAuditRowsReachTheTableThroughTheRecorderOrAReviewedInsert(t *testing.T) {
	sources := serviceSources(t)
	recorded := recordingFunctions(sources)

	var problems []string
	eventSites := map[string]bool{}
	inserts := map[string]bool{}
	for _, source := range sources {
		if source.inAuditPackage() {
			continue
		}
		for _, declaration := range source.file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			if source.importsAudit && buildsAuditEvent(source, function.Body) {
				eventSites[source.path] = true
				if !recorded[source.dir][function.Name.Name] {
					problems = append(problems, source.path+":"+function.Name.Name+
						" builds an audit.Event that no Record call receives")
				}
			}
		}
		for _, statement := range rawAuditInserts(source.file) {
			inserts[source.path] = true
			eventType, reviewed := reviewedRawInserts[source.path]
			if !reviewed {
				problems = append(problems, source.path+" writes centry.audit_events with raw SQL; write through "+
					"audit.Recorder, or review the writer and add it to reviewedRawInserts")
				continue
			}
			if !KnownEventType(eventType) || !strings.Contains(statement, "'"+eventType+"'") {
				problems = append(problems, source.path+": the reviewed insert does not write event type "+
					strconv.Quote(eventType)+" of the vocabulary")
			}
			// ADR-0058 E11.1b (issue 2709): no product writer stores an
			// email; only the legacy-shaped fixture models the old rows.
			if source.path != legacyShapeFixture && insertNamesUserEmail.MatchString(statement) {
				problems = append(problems, source.path+": the reviewed insert writes user_email; name a person "+
					"by user_id and a caller that is not a user by actor_label")
			}
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("audit writers off the reviewed paths:\n%s", strings.Join(problems, "\n"))
	}
	for path := range reviewedRawInserts {
		if !inserts[path] {
			t.Errorf("the reviewed raw writer %s was not found; remove it from the list, or the matcher went blind", path)
		}
	}
	for _, path := range knownEventSites {
		if !eventSites[path] {
			t.Errorf("the guard did not find the audit.Event literal in %s; the matcher went blind", path)
		}
	}
}

// reviewedRawInserts are the writers that insert into centry.audit_events
// with SQL of their own, and the event type each writes. Their rows get a
// trace identity from the trigger of shared 0301.
var reviewedRawInserts = map[string]string{
	// The browser session relay: one INSERT ... SELECT per pass.
	"internal/auth/browsersession/lifecycle.go": EventTypeSession,
	// Once per cluster, guarded by NOT EXISTS in the same statement.
	"internal/infra/db/repos/cloud_executor_attestation.go": EventTypeAdminTask,
	// Synchronous: an export or read the trail cannot record is refused.
	"internal/infra/db/repos/entitlements.go":    EventTypeAPI,
	"internal/infra/db/repos/run_steps.go":       EventTypeAPI,
	"internal/infra/db/repos/access_review.go":   EventTypeAPI,
	"internal/api/v2/eliteacore/audit_export.go": EventTypeAPI,
	// The switch to GUIDs (ADR-0068): the closing row of the old chain and the
	// opening row of the new one, written in the transaction that moves the head.
	"internal/guidswitch/audit.go": EventTypeAdminTask,
	// The legacy-shaped fixture of the database tests.
	"internal/infra/db/dbtest/legacyshape/legacyshape.go": EventTypeAPI,
	// Test producer of the no-content journey (ADR-0058 E3.12, issue 2386):
	// plants one row it then changes behind the chain triggers, so the
	// scheduled chain verifier finds a break, and puts it back. It needs the
	// row's id at once, which the Recorder does not answer.
	"internal/securitysignal/signaltest/chain_verifier.go": EventTypeAPI,
}

var knownEventSites = []string{
	"cmd/elitea-main/kill_switch.go",
	"internal/api/middleware/audit.go",
	"internal/api/nativeauth/token.go",
	"internal/api/v2/agentexecution/steering.go",
	"internal/application/egressaudit/merger.go",
	"internal/llmproxy/metered_audit.go",
}

// legacyShapeFixture builds rows the way releases before shared 0336 wrote
// them, user_email included.
const legacyShapeFixture = "internal/infra/db/dbtest/legacyshape/legacyshape.go"

var insertNamesUserEmail = regexp.MustCompile(`(?i)\buser_email\b`)

var rawAuditInsert = regexp.MustCompile(`(?i)\bINSERT\s+INTO\s+centry\.audit_events\b`)

func rawAuditInserts(file *ast.File) []string {
	var statements []string
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(literal.Value)
		if err == nil && rawAuditInsert.MatchString(value) {
			statements = append(statements, value)
		}
		return true
	})
	return statements
}

func buildsAuditEvent(source sourceFile, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		if literal, ok := node.(*ast.CompositeLit); ok && source.isAuditType(literal.Type, "Event") {
			found = true
		}
		return !found
	})
	return found
}

// recordingFunctions answers, per package directory, the functions whose
// audit.Event reaches a Record call:
//   - a function that calls Record itself;
//   - a wrapper: takes an audit.Event and calls Record (or another wrapper);
//   - a builder: returns an audit.Event, and a same-package call to Record or
//     a wrapper passes a call of it as an argument.
func recordingFunctions(sources []sourceFile) map[string]map[string]bool {
	type function struct {
		decl    *ast.FuncDecl
		takes   bool
		returns bool
	}
	byDir := map[string][]function{}
	for _, source := range sources {
		if !source.importsAudit {
			continue
		}
		for _, declaration := range source.file.Decls {
			decl, ok := declaration.(*ast.FuncDecl)
			if !ok || decl.Body == nil {
				continue
			}
			byDir[source.dir] = append(byDir[source.dir], function{
				decl:    decl,
				takes:   fieldsHaveAuditEvent(source, decl.Type.Params),
				returns: fieldsHaveAuditEvent(source, decl.Type.Results),
			})
		}
	}

	result := map[string]map[string]bool{}
	for dir, functions := range byDir {
		sinks := map[string]bool{"Record": true, "WriteInTx": true}
		// Wrappers, to a fixed point (a wrapper may call another).
		for changed := true; changed; {
			changed = false
			for _, f := range functions {
				if f.takes && !sinks[f.decl.Name.Name] && callsAny(f.decl.Body, sinks) {
					sinks[f.decl.Name.Name] = true
					changed = true
				}
			}
		}
		recorded := map[string]bool{}
		for _, f := range functions {
			if callsAny(f.decl.Body, sinks) {
				recorded[f.decl.Name.Name] = true
			}
		}
		// Builders consumed by a sink call anywhere in the package.
		for _, f := range functions {
			if !f.returns {
				continue
			}
			bodies := make([]*ast.BlockStmt, 0, len(functions))
			for _, other := range functions {
				bodies = append(bodies, other.decl.Body)
			}
			if passedToSink(bodies, f.decl.Name.Name, sinks) {
				recorded[f.decl.Name.Name] = true
			}
		}
		result[dir] = recorded
	}
	return result
}

func passedToSink(bodies []*ast.BlockStmt, builder string, sinks map[string]bool) bool {
	for _, body := range bodies {
		found := false
		ast.Inspect(body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || !sinks[calleeName(call)] {
				return true
			}
			for _, argument := range call.Args {
				if inner, ok := argument.(*ast.CallExpr); ok && calleeName(inner) == builder {
					found = true
				}
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

func fieldsHaveAuditEvent(source sourceFile, fields *ast.FieldList) bool {
	if fields == nil {
		return false
	}
	for _, field := range fields.List {
		if source.isAuditType(field.Type, "Event") {
			return true
		}
	}
	return false
}

func callsAny(body *ast.BlockStmt, names map[string]bool) bool {
	called := false
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && names[calleeName(call)] {
			called = true
		}
		return !called
	})
	return called
}

func calleeName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}
