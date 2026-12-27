package audit

import (
	"go/ast"
	"go/token"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestEveryEventTypeIsInTheVocabulary — ADR-0058 E10.2, issue 2474.
//
// `event_type` is free text, so a writer that invents a type breaks nothing in
// CI and its rows land on no tab the page asks for. This test reads the source
// of the whole service: every value given to the EventType field of an
// audit.Event or audit.Annotation literal, and every constant or literal
// assigned to an EventType field in a file that records audit events, must be
// one of audit.EventTypes. A value it cannot resolve to a constant fails too,
// so the check cannot be dodged by indirection it does not follow.
func TestEveryEventTypeIsInTheVocabulary(t *testing.T) {
	seen := map[string]bool{}
	var problems []string
	for _, source := range serviceSources(t) {
		if !source.importsAudit && !source.inAuditPackage() {
			continue
		}
		constants := packageStringConstants(t, source.dir)
		check := func(position token.Pos, value ast.Expr, where string) {
			name, ok := resolveEventType(source, constants, value)
			if !ok {
				problems = append(problems, source.path+" "+where+": EventType is not a constant this test can resolve")
				return
			}
			if !KnownEventType(name) {
				problems = append(problems, source.path+" "+where+": EventType "+strconv.Quote(name)+
					" is not in audit.EventTypes")
				return
			}
			seen[name] = true
		}
		ast.Inspect(source.file, func(node ast.Node) bool {
			switch typed := node.(type) {
			case *ast.CompositeLit:
				if !source.isAuditType(typed.Type, "Event") && !source.isAuditType(typed.Type, "Annotation") {
					return true
				}
				for _, element := range typed.Elts {
					pair, ok := element.(*ast.KeyValueExpr)
					if !ok {
						// Unkeyed fields: the type is not named, so refuse.
						problems = append(problems, source.path+": an unkeyed audit literal; name its fields")
						break
					}
					if key, isIdent := pair.Key.(*ast.Ident); isIdent && key.Name == "EventType" {
						check(pair.Pos(), pair.Value, "literal")
					}
				}
			case *ast.AssignStmt:
				for index, left := range typed.Lhs {
					selector, ok := left.(*ast.SelectorExpr)
					if !ok || selector.Sel.Name != "EventType" || index >= len(typed.Rhs) {
						continue
					}
					// A copy from another field (the middleware applying an
					// annotation) carries a value checked where it was set.
					if _, constantLike := constantExpression(typed.Rhs[index]); !constantLike {
						continue
					}
					check(typed.Pos(), typed.Rhs[index], "assignment")
				}
			}
			return true
		})
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("audit event types outside the vocabulary (add the type to audit.EventTypes with its tab, "+
			"and its label, colour and en.json key on the web: TestEveryAnsweredTypeHasAWebLabelAndColour):\n%s", strings.Join(problems, "\n"))
	}
	// Not vacuous: the types the Go writers are known to emit must be found.
	for _, name := range []string{EventTypeAPI, EventTypeAgent, EventTypeTool, EventTypeChat,
		EventTypeRetention, EventTypeLegalHold, EventTypeSchedule} {
		if !seen[name] {
			t.Errorf("the walk found no writer of %q; the matcher went blind", name)
		}
	}
}

// constantExpression reports whether expression is a string literal, an
// identifier or an audit.X selector: the forms a constant event type takes.
func constantExpression(expression ast.Expr) (ast.Expr, bool) {
	switch typed := expression.(type) {
	case *ast.BasicLit:
		return typed, typed.Kind == token.STRING
	case *ast.Ident:
		return typed, typed.Name != "nil"
	case *ast.SelectorExpr:
		// Only this package's constants; any other selector is a field
		// (a copy, the middleware applying an annotation).
		ident, ok := typed.X.(*ast.Ident)
		return typed, ok && ident.Name == "audit"
	}
	return nil, false
}

// resolveEventType resolves a string literal, a constant of this package
// (audit.EventTypeX) or a string constant of the file's own package.
func resolveEventType(source sourceFile, constants map[string]string, value ast.Expr) (string, bool) {
	switch typed := value.(type) {
	case *ast.BasicLit:
		if typed.Kind != token.STRING {
			return "", false
		}
		unquoted, err := strconv.Unquote(typed.Value)
		return unquoted, err == nil
	case *ast.SelectorExpr:
		if ident, ok := typed.X.(*ast.Ident); ok && ident.Name == "audit" && source.importsAudit {
			return auditConstant(typed.Sel.Name)
		}
	case *ast.Ident:
		if source.inAuditPackage() {
			return auditConstant(typed.Name)
		}
		name, ok := constants[typed.Name]
		return name, ok
	}
	return "", false
}

// auditConstant maps this package's EventType* constants to their values.
func auditConstant(name string) (string, bool) {
	value, ok := map[string]string{
		"EventTypeAPI": EventTypeAPI, "EventTypeAgent": EventTypeAgent, "EventTypeTool": EventTypeTool,
		"EventTypeChat": EventTypeChat, "EventTypeSession": EventTypeSession,
		"EventTypeRetention": EventTypeRetention, "EventTypeLegalHold": EventTypeLegalHold,
		"EventTypeSchedule": EventTypeSchedule, "EventTypeAdminTask": EventTypeAdminTask,
	}[name]
	return value, ok
}

// packageStringConstants reads the string constants of the package in dir:
// a literal, or an audit.EventType* constant.
func packageStringConstants(t *testing.T, dir string) map[string]string {
	t.Helper()
	constants := map[string]string{}
	for _, source := range serviceSourcesIn(t, dir) {
		for _, declaration := range source.file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for index, name := range value.Names {
					if index >= len(value.Values) {
						continue
					}
					if resolved, ok := resolveEventType(source, nil, value.Values[index]); ok {
						constants[name.Name] = resolved
					}
				}
			}
		}
	}
	return constants
}

var sourcesByDir map[string][]sourceFile

func serviceSourcesIn(t *testing.T, dir string) []sourceFile {
	t.Helper()
	if sourcesByDir == nil {
		sourcesByDir = map[string][]sourceFile{}
		for _, source := range serviceSources(t) {
			sourcesByDir[source.dir] = append(sourcesByDir[source.dir], source)
		}
	}
	return sourcesByDir[dir]
}

// TestVocabularyAnswersEveryTypeAndTheLegacyOnes — the Audit Trail page lists
// its type filter from GET /api/v2/console/audit/event_types (ADR-0058 E10.8,
// issue 3646), which answers Vocabulary. Every member of EventTypes is there,
// in order, with its tab and not legacy; then the legacy types, on the user
// tab, marked legacy. Every entry has a label key in the web's namespace.
func TestVocabularyAnswersEveryTypeAndTheLegacyOnes(t *testing.T) {
	answer := Vocabulary()
	if len(answer) != len(EventTypes)+len(LegacyEventTypes) {
		t.Fatalf("Vocabulary has %d entries, want %d EventTypes + %d legacy", len(answer),
			len(EventTypes), len(LegacyEventTypes))
	}
	for index, entry := range EventTypes {
		got := answer[index]
		if got.EventType != entry.Name || got.Tab != entry.Tab || got.Legacy {
			t.Errorf("entry %d = %+v, want %s on tab %s, not legacy", index, got, entry.Name, entry.Tab)
		}
	}
	for index, name := range LegacyEventTypes {
		got := answer[len(EventTypes)+index]
		if got.EventType != name || got.Tab != TabUser || !got.Legacy {
			t.Errorf("legacy entry %d = %+v, want %s on the user tab, legacy", index, got, name)
		}
	}
	if !reflect.DeepEqual(LegacyEventTypes, []string{"socketio", "rpc", "llm"}) {
		t.Fatalf("LegacyEventTypes = %v", LegacyEventTypes)
	}
	labels := map[string]string{}
	for _, entry := range answer {
		labels[entry.EventType] = entry.LabelKey
		if !strings.HasPrefix(entry.LabelKey, "pages.admin.audit.type.") {
			t.Errorf("%s: label key %q", entry.EventType, entry.LabelKey)
		}
		if KnownEventType(entry.EventType) && entry.Legacy {
			t.Errorf("%s is in EventTypes and marked legacy", entry.EventType)
		}
		if !FilterableEventType(entry.EventType) {
			t.Errorf("%s is answered but not filterable", entry.EventType)
		}
	}
	for name, want := range map[string]string{
		"api": "pages.admin.audit.type.api", "legal_hold": "pages.admin.audit.type.legalHold",
		"admin_task": "pages.admin.audit.type.adminTask", "socketio": "pages.admin.audit.type.socketio",
	} {
		if labels[name] != want {
			t.Errorf("%s: label key %q, want %q", name, labels[name], want)
		}
	}
	for _, unknown := range []string{"", "API", "audit", "legal_hold,api", "retention "} {
		if FilterableEventType(unknown) {
			t.Errorf("%q is filterable", unknown)
		}
	}
}

// Every vocabulary entry names a tab, and the system tab is not empty: the
// user tab is defined as "not a system type".
func TestEveryEventTypeHasATab(t *testing.T) {
	names := map[string]bool{}
	for _, entry := range EventTypes {
		if entry.Tab != TabUser && entry.Tab != TabSystem {
			t.Errorf("%s: tab %q", entry.Name, entry.Tab)
		}
		if names[entry.Name] {
			t.Errorf("%s is listed twice", entry.Name)
		}
		names[entry.Name] = true
		if len(entry.Name) > maxEventType {
			t.Errorf("%s is longer than the event_type column", entry.Name)
		}
	}
	if !reflect.DeepEqual(SystemEventTypes(), []string{EventTypeSchedule, EventTypeAdminTask}) {
		t.Fatalf("system types = %v", SystemEventTypes())
	}
}
