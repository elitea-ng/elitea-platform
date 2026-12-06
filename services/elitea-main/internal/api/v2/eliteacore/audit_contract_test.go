package eliteacore_test

// The Audit Trail reads in the contract (ADR-0058 E10.5a, issue 2477).
//
// Five reads were served with no entry in api/openapi/v2.yaml, so no generated
// client, mock or contract test saw what they answer. This file holds them to
// the spec from both sides: every example of the five operations validates
// against its schema and covers the rows the writers really store (here), and
// the handlers' answers over such rows validate against the same schema and
// carry exactly the examples' keys (audit_contract_postgres_integration_test.go).

import (
	"reflect"
	"sort"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	specfiles "github.com/elitea-ng/elitea-platform/services/elitea-main/api/openapi"
)

// auditReadOperations are the five reads, by operationId, with the path the
// router serves them on (internal/api/router.go).
var auditReadOperations = map[string]string{
	"listAuditSpans":          "/elitea_core/audit/administration",
	"listAuditTraces":         "/elitea_core/audit_traces/administration",
	"getAuditSpanHeatmap":     "/elitea_core/audit_heatmap/administration",
	"getAuditTraceHeatmap":    "/elitea_core/audit_trace_heatmap/administration",
	"listProjectUserActivity": "/elitea_core/project_user_activity/administration",
}

type auditReadContract struct {
	schema   *openapi3.Schema
	examples map[string]any
}

// loadAuditReadContracts reads each operation's 200 schema and examples from
// the embedded spec, the document the server ships.
func loadAuditReadContracts(t *testing.T) map[string]auditReadContract {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromData(specfiles.SpecYAML)
	if err != nil {
		t.Fatal(err)
	}
	contracts := map[string]auditReadContract{}
	for operationID, path := range auditReadOperations {
		item := doc.Paths.Value(path)
		if item == nil || item.Get == nil || item.Get.OperationID != operationID {
			t.Fatalf("v2.yaml has no GET %s with operationId %s", path, operationID)
		}
		ok := item.Get.Responses.Value("200")
		if ok == nil || ok.Value == nil || ok.Value.Content.Get("application/json") == nil {
			t.Fatalf("%s declares no JSON 200", operationID)
		}
		media := ok.Value.Content.Get("application/json")
		examples := map[string]any{}
		for name, example := range media.Examples {
			examples[name] = example.Value.Value
		}
		if len(examples) == 0 {
			t.Fatalf("%s has no 200 example", operationID)
		}
		contracts[operationID] = auditReadContract{schema: media.Schema.Value, examples: examples}
	}
	return contracts
}

func TestAuditReadExamplesValidateAgainstTheirSchemas(t *testing.T) {
	for operationID, contract := range loadAuditReadContracts(t) {
		for name, example := range contract.examples {
			if err := contract.schema.VisitJSON(example); err != nil {
				t.Errorf("%s example %s does not match its schema: %v", operationID, name, err)
			}
		}
	}
}

// The span and trace examples show what the writers store (issue 2477 scope):
// a row with no trace id, a legal_hold row, a session row, no tool_name, and
// a deleted person (a user id, no email).
func TestAuditReadExamplesShowTheRowsTheWritersStore(t *testing.T) {
	contracts := loadAuditReadContracts(t)

	spans := exampleRows(t, contracts["listAuditSpans"])
	var untraced, legalHold, session, deleted bool
	for _, row := range spans {
		untraced = untraced || row["trace_id"] == nil
		legalHold = legalHold || row["event_type"] == "legal_hold"
		session = session || row["event_type"] == "session"
		deleted = deleted || (row["user_id"] != nil && row["user_email"] == nil)
		if row["tool_name"] != nil || row["model_name"] != nil {
			t.Errorf("span example %v fills tool_name or model_name, which no writer does", row["id"])
		}
	}
	if !untraced || !legalHold || !session || !deleted {
		t.Fatalf("span examples: untraced=%v legal_hold=%v session=%v deleted person=%v, want all",
			untraced, legalHold, session, deleted)
	}

	traces := exampleRows(t, contracts["listAuditTraces"])
	var rowKey, deletedTrace bool
	for _, row := range traces {
		if key, _ := row["trace_id"].(string); len(key) > 4 && key[:4] == "row-" {
			rowKey = true
		}
		deletedTrace = deletedTrace || (row["user_id"] != nil && row["user_email"] == nil)
	}
	if !rowKey || !deletedTrace {
		t.Fatalf("trace examples: row-<id> key=%v deleted person=%v, want both", rowKey, deletedTrace)
	}

	// The schemas state every key the handlers write as required: a client
	// may rely on each key being present, null or not.
	for _, name := range []string{"listAuditSpans", "listAuditTraces"} {
		rows := contracts[name].schema.Properties["rows"].Value.Items.Value
		required := append([]string(nil), rows.Required...)
		properties := make([]string, 0, len(rows.Properties))
		for key := range rows.Properties {
			properties = append(properties, key)
		}
		sort.Strings(required)
		sort.Strings(properties)
		if !reflect.DeepEqual(required, properties) {
			t.Errorf("%s row: required %v, properties %v", name, required, properties)
		}
	}
}

func exampleRows(t *testing.T, contract auditReadContract) []map[string]any {
	t.Helper()
	var rows []map[string]any
	for _, example := range contract.examples {
		body, _ := example.(map[string]any)
		list, _ := body["rows"].([]any)
		for _, item := range list {
			if row, ok := item.(map[string]any); ok {
				rows = append(rows, row)
			}
		}
	}
	if len(rows) == 0 {
		t.Fatal("the examples hold no rows")
	}
	return rows
}

// sameKeys fails when actual has a key the example does not, or the other
// way round, at any depth. Each element of an actual array is compared with
// the example array's first element.
func sameKeys(t *testing.T, path string, example, actual any) {
	t.Helper()
	switch want := example.(type) {
	case map[string]any:
		got, ok := actual.(map[string]any)
		if !ok {
			t.Errorf("%s: the handler answered %T where the example has an object", path, actual)
			return
		}
		for key := range want {
			if _, present := got[key]; !present {
				t.Errorf("%s: the example has %q, the handler did not send it", path, key)
			}
		}
		for key, value := range got {
			exampleValue, present := want[key]
			if !present {
				t.Errorf("%s: the handler sent %q, the example does not show it", path, key)
				continue
			}
			sameKeys(t, path+"."+key, exampleValue, value)
		}
	case []any:
		got, ok := actual.([]any)
		if !ok || len(want) == 0 {
			return
		}
		for _, element := range got {
			sameKeys(t, path+"[]", want[0], element)
		}
	}
}
