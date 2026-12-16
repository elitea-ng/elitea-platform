package notifications

// The guard of the one event-type list (ADR-0058 finding D-8, issue 2713).
//
// TestEveryNotificationWriterUsesAListedEventType walks the Go source of
// elitea-main (internal/ and cmd/, no tests, no generated code) for every
// INSERT INTO centry.notifications, finds the expression the event_type
// column is bound to, and follows it to its value without a type checker:
// through string() conversions, constants (in any package), function
// parameters (to every caller of the function), function literals and local
// variables. A value counts only when the chain ends at an EventType
// constant of this package that writtenTypes lists. A string literal, a
// constant of another package that is not an alias of a listed constant, a
// computed string or an unresolvable expression fails the test. The sqlc
// queries (internal/db/queries) are checked the same way: their event_type
// is a SQL literal, which must be a written type.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

// moduleRoot is services/elitea-main, seen from this package.
var moduleRoot = filepath.Join("..", "..", "..")

// knownWriterFiles must each hold at least one sink, so the matcher cannot
// go blind without failing.
var knownWriterFiles = []string{
	"internal/api/v2/moderation/requests.go",
	"internal/infra/db/repos/agent_heartbeats.go",
	"internal/infra/db/repos/approval_unattended.go",
	"internal/infra/db/repos/chat_mention_notification.go",
	"internal/infra/db/repos/credential_inventory.go",
	"internal/infra/db/repos/membership_notification.go",
	"internal/infra/db/repos/pat_expiry_notification.go",
	"internal/infra/db/repos/run_finished.go",
	"internal/infra/db/repos/workspace_handoffs.go",
	"internal/marketplace/notify.go",
	"internal/securitysignal/notify/bell.go",
}

var knownQueryFiles = []string{
	"internal/db/queries/artifact_storage.sql",
	"internal/db/queries/index_schedules.sql",
	"internal/db/queries/runtime_index_ingest.sql",
}

func TestEveryNotificationWriterUsesAListedEventType(t *testing.T) {
	modulePath := readModulePath(t, moduleRoot)
	result := checkWriters(t, moduleRoot, modulePath)
	for _, problem := range result.problems {
		t.Error(problem)
	}
	for _, file := range knownWriterFiles {
		if result.sinkFiles[file] == 0 {
			t.Errorf("%s: no INSERT INTO centry.notifications found; the guard went blind or the writer moved (update knownWriterFiles)", file)
		}
	}

	queryValues, queryFiles, queryProblems := checkQueries(t, filepath.Join(moduleRoot, "internal", "db", "queries"))
	for _, problem := range queryProblems {
		t.Error(problem)
	}
	for _, file := range knownQueryFiles {
		if queryFiles[filepath.Base(file)] == 0 {
			t.Errorf("%s: no INSERT INTO centry.notifications found (update knownQueryFiles)", file)
		}
	}

	// The list holds exactly the values the writers bind: no written type
	// is missing, and none is listed that nothing writes (move such a type
	// to legacyTypes).
	written := map[string]bool{}
	for value := range result.values {
		written[value] = true
	}
	for value := range queryValues {
		written[value] = true
	}
	for _, listed := range writtenTypes {
		if !written[string(listed)] {
			t.Errorf("%q is in writtenTypes but no writer binds it; move it to legacyTypes or remove it", listed)
		}
	}
	for value := range written {
		if !isWritten(value) {
			t.Errorf("a writer binds %q, which writtenTypes does not list", value)
		}
	}
}

func TestEveryEventTypeConstantIsListedOnce(t *testing.T) {
	declared := declaredConstants(t, ".")
	listed := map[string]int{}
	for _, list := range [][]EventType{writtenTypes, legacyTypes} {
		for _, value := range list {
			listed[string(value)]++
		}
	}
	for name, value := range declared {
		if listed[value] != 1 {
			t.Errorf("%s (%q) is listed %d times in writtenTypes and legacyTypes; want once", name, value, listed[value])
		}
	}
	if len(listed) != len(declared) {
		t.Errorf("the lists name %d values, the constants %d", len(listed), len(declared))
	}
}

// The domain's copies of the delegation types name the list's values.
func TestDelegationDomainTypesAgreeWithTheList(t *testing.T) {
	for _, pair := range [][2]string{
		{dg.NotifyStale, string(EventTypeDelegationGrantStale)},
		{dg.NotifyClosureGrew, string(EventTypeDelegationClosureGrew)},
		{dg.NotifyLegacyPending, string(EventTypeDelegationLegacyPending)},
	} {
		if pair[0] != pair[1] {
			t.Errorf("delegationgrant names %q, the list %q", pair[0], pair[1])
		}
	}
}

// Every type the web and mobile clients name is a listed type: a client
// enumeration is checked against this list, never copied by hand.
func TestClientNotificationTypesAreListed(t *testing.T) {
	repoRoot := filepath.Join(moduleRoot, "..", "..")
	web := readFile(t, filepath.Join(repoRoot, "apps", "elitea-web", "src", "entities", "notification", "model", "types.ts"))
	start := strings.Index(web, "export type NotificationEventType =")
	if start < 0 {
		t.Fatal("web: NotificationEventType not found")
	}
	end := strings.Index(web[start:], ";")
	union := web[start : start+end]
	values := regexp.MustCompile(`'([a-z0-9_]+)'`).FindAllStringSubmatch(union, -1)
	if len(values) < 10 {
		t.Fatalf("web: only %d NotificationEventType members parsed", len(values))
	}
	for _, value := range values {
		if !KnownEventType(value[1]) {
			t.Errorf("web NotificationEventType names %q, which the Go list does not", value[1])
		}
	}

	mobile := readFile(t, filepath.Join(repoRoot, "apps", "elitea-mobile", "src", "features", "notifications", "notificationModel.ts"))
	mention := regexp.MustCompile(`export const MENTION_EVENT = '([a-z0-9_]+)'`).FindStringSubmatch(mobile)
	if mention == nil {
		t.Fatal("mobile: MENTION_EVENT not found")
	}
	if !KnownEventType(mention[1]) {
		t.Errorf("mobile MENTION_EVENT is %q, which the Go list does not name", mention[1])
	}
}

// The guard fails on a writer outside the list: a literal, a constant that
// is not an alias of a listed one, a computed value and a legacy type each
// fail; an alias and a typed parameter pass.
func TestTheGuardRefusesAWriterOutsideTheList(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.test/m\n")
	write("internal/application/notifications/event_types.go", `package notifications
type EventType string
const EventTypeGood EventType = "good"
const EventTypeLegacyOld EventType = "old"
`)
	write("internal/good/good.go", `package good
import "example.test/m/internal/application/notifications"
const Alias = notifications.EventTypeGood
func insert(db DB, et notifications.EventType) { db.Exec("INSERT INTO centry.notifications (user_id, event_type) VALUES ($1, $2)", 1, string(et)) }
func A(db DB) { insert(db, Alias) }
func B(db DB) { db.Exec("INSERT INTO centry.notifications (user_id, event_type) VALUES ($1, $2)", 1, string(notifications.EventTypeGood)) }
`)
	write("internal/bad/literal.go", `package bad
func A(db DB) { db.Exec("INSERT INTO centry.notifications (user_id, event_type) VALUES ($1, 'bogus')", 1) }
`)
	write("internal/bad/localconst.go", `package bad
const mine = "bogus"
func B(db DB) { db.Exec("INSERT INTO centry.notifications (user_id, event_type) VALUES ($1, $2)", 1, mine) }
`)
	write("internal/bad/computed.go", `package bad
func C(db DB, s string) { db.Exec("INSERT INTO centry.notifications (user_id, event_type) VALUES ($1, $2)", 1, "x_"+s) }
`)
	write("internal/bad/legacy.go", `package bad
import "example.test/m/internal/application/notifications"
func D(db DB) { db.Exec("INSERT INTO centry.notifications (user_id, event_type) VALUES ($1, $2)", 1, string(notifications.EventTypeLegacyOld)) }
`)
	result := checkWritersWith(root, "example.test/m", map[string]bool{"good": true})
	failed := map[string]bool{}
	for _, problem := range result.problems {
		failed[strings.SplitN(problem, ":", 2)[0]] = true
	}
	for _, file := range []string{"internal/bad/literal.go", "internal/bad/localconst.go", "internal/bad/computed.go", "internal/bad/legacy.go"} {
		if !failed[file] {
			t.Errorf("%s: the guard did not refuse it (problems: %v)", file, result.problems)
		}
	}
	if failed["internal/good/good.go"] {
		t.Errorf("good.go was refused: %v", result.problems)
	}
	if !result.values["good"] || result.sinkFiles["internal/good/good.go"] != 2 {
		t.Errorf("good.go: values %v, sinks %v", result.values, result.sinkFiles)
	}
}

func TestEventTypeSlot(t *testing.T) {
	cases := map[string]string{
		"INSERT INTO centry.notifications (uuid, is_seen, user_id, meta, event_type, created_at) VALUES ($1::uuid, FALSE, $2, jsonb_build_object('a', 1), $5, now())": "$5",
		"INSERT INTO centry.notifications (uuid, event_type) SELECT gen_random_uuid(), $4 FROM unnest($1::bigint[]) AS s(x)":                                          "$4",
		"INSERT INTO centry.notifications (\n  uuid,\n  event_type\n) VALUES (\n  $1, 'index_data_changed'\n) ON CONFLICT (uuid) DO NOTHING":                          "'index_data_changed'",
		"INSERT INTO centry.notifications (event_type, meta) VALUES ($3::text, '{\"a\": \"b, c\"}')":                                                                  "$3",
	}
	for sql, want := range cases {
		got, err := eventTypeSlot(sql)
		if err != nil || got != want {
			t.Errorf("eventTypeSlot(%q) = %q, %v; want %q", sql, got, err, want)
		}
	}
}

func isWritten(value string) bool {
	for _, t := range writtenTypes {
		if string(t) == value {
			return true
		}
	}
	return false
}

/* ── the checker ───────────────────────────────────────────────────────── */

const notificationsDir = "internal/application/notifications"

type checkResult struct {
	problems  []string
	values    map[string]bool
	sinkFiles map[string]int
}

func checkWriters(t *testing.T, root, modulePath string) checkResult {
	t.Helper()
	written := map[string]bool{}
	for _, value := range writtenTypes {
		written[string(value)] = true
	}
	return checkWritersWith(root, modulePath, written)
}

type sourceFile struct {
	rel     string
	pkgPath string
	file    *ast.File
	imports map[string]string // local name -> import path
}

type callSite struct {
	call  *ast.CallExpr
	src   *sourceFile
	stack []ast.Node
}

type checker struct {
	modulePath, notificationsPath string
	written                       map[string]bool
	files                         []*sourceFile
	consts                        map[string]*constDecl // pkgPath.name
	calls                         []callSite
	visiting                      map[ast.Node]bool
}

type constDecl struct {
	expr ast.Expr
	src  *sourceFile
}

func checkWritersWith(root, modulePath string, written map[string]bool) checkResult {
	c := &checker{
		modulePath: modulePath, notificationsPath: modulePath + "/" + notificationsDir,
		written: written, consts: map[string]*constDecl{}, visiting: map[ast.Node]bool{},
	}
	result := checkResult{values: map[string]bool{}, sinkFiles: map[string]int{}}
	if err := c.load(root); err != nil {
		result.problems = append(result.problems, "load: "+err.Error())
		return result
	}
	for _, site := range c.calls {
		for index, arg := range site.call.Args {
			sql, ok := stringLiteral(arg)
			if !ok || !insertsNotification(sql) {
				continue
			}
			result.sinkFiles[site.src.rel]++
			where := fmt.Sprintf("%s:%d", site.src.rel, lineOf(site.call))
			slot, err := eventTypeSlot(sql)
			if err != nil {
				result.problems = append(result.problems, fmt.Sprintf("%s: %v", where, err))
				continue
			}
			if !strings.HasPrefix(slot, "$") {
				result.problems = append(result.problems, fmt.Sprintf(
					"%s: event_type is %s in the SQL; bind a constant of the list (application/notifications) instead", where, slot))
				continue
			}
			n, err := strconv.Atoi(slot[1:])
			if err != nil || index+n >= len(site.call.Args) {
				result.problems = append(result.problems, fmt.Sprintf("%s: event_type %s names no argument", where, slot))
				continue
			}
			values, err := c.resolve(site.call.Args[index+n], site.src, site.stack)
			if err != nil {
				result.problems = append(result.problems, fmt.Sprintf("%s: event_type: %v", where, err))
				continue
			}
			for _, value := range values {
				result.values[value] = true
			}
		}
	}
	return result
}

func lineOf(node ast.Node) int { return fileSet.Position(node.Pos()).Line }

var fileSet = token.NewFileSet()

func (c *checker) load(root string) error {
	for _, dir := range []string{"internal", "cmd"} {
		base := filepath.Join(root, dir)
		if _, err := os.Stat(base); err != nil {
			continue
		}
		err := filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "sqlcgen" || entry.Name() == "testdata" || entry.Name() == "generated" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".gen.go") {
				return nil
			}
			file, err := parser.ParseFile(fileSet, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			src := &sourceFile{rel: rel, pkgPath: c.modulePath + "/" + filepath.ToSlash(filepath.Dir(rel)),
				file: file, imports: map[string]string{}}
			for _, spec := range file.Imports {
				importPath, _ := strconv.Unquote(spec.Path.Value)
				name := importPath[strings.LastIndex(importPath, "/")+1:]
				if spec.Name != nil {
					name = spec.Name.Name
				}
				src.imports[name] = importPath
			}
			c.files = append(c.files, src)
			c.index(src)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) index(src *sourceFile) {
	for _, decl := range src.file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if i < len(value.Values) {
					c.consts[src.pkgPath+"."+name.Name] = &constDecl{expr: value.Values[i], src: src}
				}
			}
		}
	}
	var stack []ast.Node
	ast.Inspect(src.file, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if call, ok := node.(*ast.CallExpr); ok {
			c.calls = append(c.calls, callSite{call: call, src: src, stack: append([]ast.Node(nil), stack...)})
		}
		stack = append(stack, node)
		return true
	})
}

// resolve follows expr to the event-type values it can take.
func (c *checker) resolve(expr ast.Expr, src *sourceFile, stack []ast.Node) ([]string, error) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return c.resolve(e.X, src, stack)
	case *ast.CallExpr:
		if len(e.Args) == 1 && c.isConversion(e.Fun, src) {
			return c.resolve(e.Args[0], src, stack)
		}
		return nil, fmt.Errorf("%s is a call, not a constant of the list", render(expr))
	case *ast.SelectorExpr:
		pkg, ok := e.X.(*ast.Ident)
		if !ok {
			return nil, fmt.Errorf("%s is not a constant of the list", render(expr))
		}
		importPath, ok := src.imports[pkg.Name]
		if !ok {
			return nil, fmt.Errorf("%s is a field or method, not a constant of the list", render(expr))
		}
		return c.resolveConst(importPath, e.Sel.Name)
	case *ast.Ident:
		return c.resolveIdent(e, src, stack)
	}
	return nil, fmt.Errorf("%s is not a constant of the list", render(expr))
}

func (c *checker) isConversion(fun ast.Expr, src *sourceFile) bool {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name == "string" || (src.pkgPath == c.notificationsPath && f.Name == "EventType")
	case *ast.SelectorExpr:
		pkg, ok := f.X.(*ast.Ident)
		return ok && src.imports[pkg.Name] == c.notificationsPath && f.Sel.Name == "EventType"
	}
	return false
}

func (c *checker) resolveConst(pkgPath, name string) ([]string, error) {
	decl, ok := c.consts[pkgPath+"."+name]
	if !ok {
		return nil, fmt.Errorf("%s.%s is not a constant", pkgPath[strings.LastIndex(pkgPath, "/")+1:], name)
	}
	if pkgPath == c.notificationsPath {
		literal, ok := stringLiteral(decl.expr)
		if !ok {
			return nil, fmt.Errorf("notifications.%s is not a string constant", name)
		}
		if !c.written[literal] {
			return nil, fmt.Errorf("notifications.%s (%q) is not a written type of the list", name, literal)
		}
		return []string{literal}, nil
	}
	if _, ok := stringLiteral(decl.expr); ok {
		return nil, fmt.Errorf("%s is a string literal; make it an alias of a constant of the list (application/notifications)", name)
	}
	return c.resolve(decl.expr, decl.src, nil)
}

func (c *checker) resolveIdent(ident *ast.Ident, src *sourceFile, stack []ast.Node) ([]string, error) {
	// Innermost function first: a parameter, then a local variable.
	for i := len(stack) - 1; i >= 0; i-- {
		var params *ast.FieldList
		var body *ast.BlockStmt
		switch fn := stack[i].(type) {
		case *ast.FuncDecl:
			params, body = fn.Type.Params, fn.Body
		case *ast.FuncLit:
			params, body = fn.Type.Params, fn.Body
		default:
			continue
		}
		if index, ok := paramIndex(params, ident.Name); ok {
			return c.resolveParam(stack[:i+1], src, index)
		}
		if values, found, err := c.resolveLocal(ident.Name, body, src, stack[:i+1]); found {
			return values, err
		}
	}
	if _, ok := c.consts[src.pkgPath+"."+ident.Name]; ok {
		return c.resolveConst(src.pkgPath, ident.Name)
	}
	return nil, fmt.Errorf("%s resolves to no constant, parameter or variable", ident.Name)
}

func paramIndex(params *ast.FieldList, name string) (int, bool) {
	if params == nil {
		return 0, false
	}
	index := 0
	for _, field := range params.List {
		if len(field.Names) == 0 {
			index++
			continue
		}
		for _, n := range field.Names {
			if n.Name == name {
				return index, true
			}
			index++
		}
	}
	return 0, false
}

// resolveLocal resolves every assignment to a local variable in body.
func (c *checker) resolveLocal(name string, body *ast.BlockStmt, src *sourceFile, stack []ast.Node) ([]string, bool, error) {
	if body == nil {
		return nil, false, nil
	}
	var rhs []ast.Expr
	declared := false
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
					declared = true
					if len(n.Rhs) == len(n.Lhs) {
						rhs = append(rhs, n.Rhs[i])
					} else {
						rhs = append(rhs, nil)
					}
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if id.Name == name {
					declared = true
					if i < len(n.Values) {
						rhs = append(rhs, n.Values[i])
					}
				}
			}
		}
		return true
	})
	if !declared {
		return nil, false, nil
	}
	var values []string
	for _, expr := range rhs {
		if expr == nil {
			return nil, true, fmt.Errorf("%s is assigned from a multi-value expression", name)
		}
		if _, ok := expr.(*ast.FuncLit); ok {
			return nil, true, fmt.Errorf("%s is a function", name)
		}
		got, err := c.resolve(expr, src, stack)
		if err != nil {
			return nil, true, err
		}
		values = append(values, got...)
	}
	return values, true, nil
}

// resolveParam resolves the index-th argument of every call of the function
// at the top of stack.
func (c *checker) resolveParam(stack []ast.Node, src *sourceFile, index int) ([]string, error) {
	fn := stack[len(stack)-1]
	if c.visiting[fn] {
		return nil, nil
	}
	c.visiting[fn] = true
	defer delete(c.visiting, fn)

	var matches func(site callSite) bool
	var name string
	switch f := fn.(type) {
	case *ast.FuncDecl:
		name = f.Name.Name
		method := f.Recv != nil
		matches = func(site callSite) bool {
			switch callee := site.call.Fun.(type) {
			case *ast.Ident:
				return !method && callee.Name == name && site.src.pkgPath == src.pkgPath
			case *ast.SelectorExpr:
				if callee.Sel.Name != name {
					return false
				}
				if pkg, ok := callee.X.(*ast.Ident); ok {
					if importPath, isImport := site.src.imports[pkg.Name]; isImport {
						return !method && importPath == src.pkgPath
					}
				}
				return method && (site.src.pkgPath == src.pkgPath || ast.IsExported(name))
			}
			return false
		}
	case *ast.FuncLit:
		owner := enclosingFuncDecl(stack)
		name = funcLitName(f, stack)
		if name == "" || owner == nil {
			return nil, fmt.Errorf("a parameter of an unnamed function literal cannot be followed")
		}
		matches = func(site callSite) bool {
			callee, ok := site.call.Fun.(*ast.Ident)
			return ok && callee.Name == name && site.src == src && enclosingFuncDecl(site.stack) == owner
		}
	}
	var values []string
	found := 0
	for _, site := range c.calls {
		if !matches(site) {
			continue
		}
		found++
		if index >= len(site.call.Args) {
			return nil, fmt.Errorf("a call of %s passes no argument %d", name, index)
		}
		got, err := c.resolve(site.call.Args[index], site.src, site.stack)
		if err != nil {
			return nil, fmt.Errorf("%s:%d (call of %s): %w", site.src.rel, lineOf(site.call), name, err)
		}
		values = append(values, got...)
	}
	if found == 0 {
		return nil, fmt.Errorf("%s has no caller to follow its event type to", name)
	}
	return values, nil
}

func enclosingFuncDecl(stack []ast.Node) *ast.FuncDecl {
	for i := len(stack) - 1; i >= 0; i-- {
		if fn, ok := stack[i].(*ast.FuncDecl); ok {
			return fn
		}
	}
	return nil
}

// funcLitName is the variable a function literal is assigned to.
func funcLitName(lit *ast.FuncLit, stack []ast.Node) string {
	if len(stack) < 2 {
		return ""
	}
	if assign, ok := stack[len(stack)-2].(*ast.AssignStmt); ok {
		for i, rhs := range assign.Rhs {
			if rhs == lit && i < len(assign.Lhs) {
				if id, ok := assign.Lhs[i].(*ast.Ident); ok {
					return id.Name
				}
			}
		}
	}
	return ""
}

func render(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.BasicLit:
		return e.Value
	case *ast.SelectorExpr:
		return render(e.X) + "." + e.Sel.Name
	}
	return fmt.Sprintf("an expression at offset %d", expr.Pos())
}

func stringLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

var insertNotification = regexp.MustCompile(`(?is)insert\s+into\s+centry\.notifications\s*\(`)

func insertsNotification(sql string) bool { return insertNotification.MatchString(sql) }

// eventTypeSlot returns the SQL expression bound to event_type, casts
// removed: "$5" or "'index_data_changed'".
func eventTypeSlot(sql string) (string, error) {
	loc := insertNotification.FindStringIndex(sql)
	if loc == nil {
		return "", fmt.Errorf("no INSERT INTO centry.notifications")
	}
	rest := sql[loc[1]-1:]
	cols, after, err := parenthesised(rest)
	if err != nil {
		return "", err
	}
	position := -1
	for i, col := range splitTop(cols) {
		if strings.EqualFold(strings.TrimSpace(col), "event_type") {
			position = i
		}
	}
	if position < 0 {
		return "", fmt.Errorf("the INSERT names no event_type column")
	}
	after = strings.TrimSpace(after)
	var exprs []string
	switch {
	case len(after) >= 6 && strings.EqualFold(after[:6], "VALUES"):
		values, _, err := parenthesised(strings.TrimSpace(after[6:]))
		if err != nil {
			return "", err
		}
		exprs = splitTop(values)
	case len(after) >= 6 && strings.EqualFold(after[:6], "SELECT"):
		exprs = splitTop(topLevelUntilFrom(after[6:]))
	default:
		return "", fmt.Errorf("the INSERT is neither VALUES nor SELECT")
	}
	if position >= len(exprs) {
		return "", fmt.Errorf("the INSERT binds fewer values than columns")
	}
	slot := strings.TrimSpace(exprs[position])
	if cast := strings.Index(slot, "::"); cast > 0 && !strings.HasPrefix(slot, "'") {
		slot = strings.TrimSpace(slot[:cast])
	} else if strings.HasPrefix(slot, "'") {
		if end := strings.Index(slot[1:], "'"); end >= 0 {
			slot = slot[:end+2]
		}
	}
	return slot, nil
}

// parenthesised returns the text inside the leading parenthesis of s and
// what follows its match.
func parenthesised(s string) (string, string, error) {
	if !strings.HasPrefix(s, "(") {
		return "", "", fmt.Errorf("expected ( in %q", s[:min(len(s), 40)])
	}
	depth, quoted := 0, false
	for i, r := range s {
		switch {
		case r == '\'':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth == 0 {
				return s[1:i], s[i+1:], nil
			}
		}
	}
	return "", "", fmt.Errorf("unbalanced parenthesis")
}

func splitTop(s string) []string {
	var parts []string
	depth, quoted, start := 0, false, 0
	for i, r := range s {
		switch {
		case r == '\'':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

var fromKeyword = regexp.MustCompile(`(?i)\bFROM\b`)

func topLevelUntilFrom(s string) string {
	depth, quoted := 0, false
	for i, r := range s {
		switch {
		case r == '\'':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
		case depth == 0 && (r == 'F' || r == 'f') && fromKeyword.MatchString(s[i:min(len(s), i+5)]) &&
			(i == 0 || !isWord(rune(s[i-1]))):
			return s[:i]
		}
	}
	return s
}

func isWord(r rune) bool {
	return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// checkQueries checks the sqlc queries: each INSERT INTO
// centry.notifications binds a written type as a SQL literal.
func checkQueries(t *testing.T, dir string) (map[string]bool, map[string]int, []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	values, files := map[string]bool{}, map[string]int{}
	var problems []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		body := readFile(t, filepath.Join(dir, entry.Name()))
		for _, statement := range strings.Split(body, "-- name:") {
			if !insertsNotification(statement) {
				continue
			}
			files[entry.Name()]++
			slot, err := eventTypeSlot(statement)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", entry.Name(), err))
				continue
			}
			if !strings.HasPrefix(slot, "'") {
				problems = append(problems, fmt.Sprintf(
					"%s: event_type is %s; a sqlc query writes a listed type as a literal (or extend this guard to its Go callers)", entry.Name(), slot))
				continue
			}
			value := strings.Trim(slot, "'")
			if !isWritten(value) {
				problems = append(problems, fmt.Sprintf("%s: event_type %q is not a written type of the list", entry.Name(), value))
				continue
			}
			values[value] = true
		}
	}
	return values, files, problems
}

func declaredConstants(t *testing.T, dir string) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "event_types.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if literal, ok := stringLiteral(value.Values[i]); ok {
					out[name.Name] = literal
				}
			}
		}
	}
	return out
}

func readModulePath(t *testing.T, root string) string {
	t.Helper()
	for _, line := range strings.Split(readFile(t, filepath.Join(root, "go.mod")), "\n") {
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	t.Fatal("go.mod names no module")
	return ""
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(body)
}
