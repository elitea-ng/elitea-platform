package excerpt

// No excerpt is stored in the ledger or the chain (ADR-0058 E7.2c, issue
// 2684), asserted on the schema: the ledger row type, the chained canonical
// form and the tables of the ledger (shared 0294) and of the windows (0296)
// have no field or column that can hold one. The excerpt exists only on the
// export's in-memory copy of a signal (auditexport.SignalEvidence.Excerpt).

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// walkFields reports every field path of t, following structs, pointers,
// slices and maps.
func walkFields(t reflect.Type, path string, seen map[reflect.Type]bool, visit func(path string, f reflect.StructField)) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		p := path + "." + f.Name
		visit(p, f)
		walkFields(f.Type, p, seen, visit)
	}
}

func TestTheLedgerTypesHaveNoExcerptField(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[securitysignal.Canonical](),
		reflect.TypeFor[securitysignal.Row](),
		reflect.TypeFor[securitysignal.Entry](),
		reflect.TypeFor[securitysignal.Input](),
	} {
		walkFields(typ, typ.Name(), map[reflect.Type]bool{}, func(path string, f reflect.StructField) {
			name := strings.ToLower(f.Name + " " + f.Tag.Get("json"))
			if strings.Contains(name, "excerpt") {
				t.Errorf("%s can hold an excerpt; the ledger and the chain must never hold one", path)
			}
		})
	}
	// The chained evidence holds a digest and a reference, nothing else.
	evidence := reflect.TypeFor[securitysignal.SignalEvidence]()
	var names []string
	for i := range evidence.NumField() {
		names = append(names, evidence.Field(i).Name)
	}
	if strings.Join(names, ",") != "Digest,Ref" {
		t.Fatalf("the chained signal.evidence has fields %v; a new one needs this test to show it holds no content", names)
	}
}

// The chained canonical form of a fully populated signal has no
// evidence.excerpt key.
func TestTheChainedFormHasNoExcerpt(t *testing.T) {
	start, end, part := 1, 2, 0
	c := securitysignal.Canonical{
		Form: securitysignal.CanonicalForm, EventID: "x",
		Signal: securitysignal.Signal{
			Type:     "content.prompt_injection",
			Evidence: &securitysignal.SignalEvidence{Digest: "d", Ref: "r"},
			Locator:  &securitysignal.SignalLocator{StepRef: "s", PartIndex: &part, ByteStart: &start, ByteEnd: &end},
		},
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Signal struct {
			Evidence map[string]any `json:"evidence"`
		} `json:"signal"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded.Signal.Evidence["excerpt"]; ok || strings.Contains(string(raw), "excerpt") {
		t.Fatalf("the chained form holds an excerpt: %s", raw)
	}
}

var (
	createTable = regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS (elitea_runtime\.security_signal[a-z_]*) \((.*?)\n\);`)
	alterTable  = regexp.MustCompile(`(?is)ALTER TABLE (?:IF EXISTS )?(?:ONLY )?(elitea_runtime\.security_signal[a-z_]*)\s+(.*?);`)
	addColumn   = regexp.MustCompile(`(?i)ADD COLUMN (?:IF NOT EXISTS )?([a-z_]+)\s+([a-z]+)`)
)

// ledgerTables are the tables of the ledger and its windows.
var ledgerTables = map[string]bool{"elitea_runtime.security_signals": true, "elitea_runtime.security_signal_windows": true}

// textColumns are the free text columns of the ledger tables; each holds a
// value with its own grammar, never content.
var textColumns = map[string]bool{
	// security_signals: the grammar-checked partition, type, category and
	// severity, the execution id, the clear client key (an address) and the
	// trace id.
	"partition": true, "signal_type": true, "category": true, "severity": true,
	"execution_id": true, "client_key": true, "trace_id": true,
	// security_signal_windows: the window key (a keyed digest) and the
	// client key level (an enumeration).
	"window_key": true, "client_key_level": true,
}

// ledgerColumns reads every column of the ledger tables from the shared
// migrations: each CREATE TABLE and each later ADD COLUMN.
func ledgerColumns(t *testing.T) map[string]string {
	t.Helper()
	const dir = "../../../migrations/shared"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	columns := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		raw, err := os.ReadFile(dir + "/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range createTable.FindAllStringSubmatch(string(raw), -1) {
			if !ledgerTables[table[1]] {
				continue
			}
			for _, line := range strings.Split(table[2], "\n") {
				fields := strings.Fields(strings.TrimSpace(line))
				if len(fields) < 2 || strings.HasPrefix(fields[0], "--") || fields[0] == "CONSTRAINT" {
					continue
				}
				columns[table[1]+"."+fields[0]] = strings.ToLower(strings.TrimSuffix(fields[1], ","))
			}
		}
		for _, alter := range alterTable.FindAllStringSubmatch(string(raw), -1) {
			if !ledgerTables[alter[1]] {
				continue
			}
			for _, add := range addColumn.FindAllStringSubmatch(alter[2], -1) {
				columns[alter[1]+"."+add[1]] = strings.ToLower(add[2])
			}
		}
	}
	return columns
}

// The ledger and windows tables have no column an excerpt could go to: no
// column named for it, and no free text column besides the ones listed in
// textColumns.
func TestTheLedgerTablesHaveNoExcerptColumn(t *testing.T) {
	columns := ledgerColumns(t)
	if _, ok := columns["elitea_runtime.security_signals.canonical"]; !ok {
		t.Fatal("the ledger table was not found; the parser no longer reads the migrations")
	}
	if _, ok := columns["elitea_runtime.security_signals.trace_id"]; !ok {
		t.Fatal("a later ADD COLUMN was not found; the parser no longer reads the migrations")
	}
	for column, kind := range columns {
		name := column[strings.LastIndex(column, ".")+1:]
		if strings.Contains(name, "excerpt") {
			t.Errorf("%s can hold an excerpt", column)
		}
		if (kind == "text" || strings.HasPrefix(kind, "varchar") || kind == "jsonb" || kind == "json") && !textColumns[name] {
			t.Errorf("%s is a new free text column: show that it can never hold an excerpt, then list it in textColumns", column)
		}
	}
}
