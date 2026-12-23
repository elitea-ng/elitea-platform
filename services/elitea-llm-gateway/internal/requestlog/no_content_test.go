package requestlog

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

// The request log stores no word of a request or a response. A call that
// carries masked chat text (the judge of agent monitoring) leaves only these
// transport facts and ids. The test pins the set: a new text field, here or in
// a nested struct, fails it until a person decides it is not caller content.
func TestRecordHasNoFieldThatCanHoldContent(t *testing.T) {
	allowed := map[string]bool{
		"Record.TraceID": true, "Record.ProjectID": true, "Record.UserID": true, "Record.Route": true,
		"Record.Method": true, "Record.Provider": true, "Record.Model": true, "Record.ErrorCode": true,
		"Record.ExecutionID": true, "Record.ClientSession": true, "Record.CredentialOwner": true,
		// The guardrail verdicts: detector names, taxonomy labels and counts, checked below.
		"Record.Guardrails": true,
		"Metered.Unit":      true, "Image.Size": true, "Image.Quality": true, "Image.PricingSource": true,
	}
	rt := reflect.TypeFor[Record]()
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		switch f.Type.Kind() {
		case reflect.String, reflect.Slice, reflect.Map, reflect.Interface:
			if !allowed["Record."+f.Name] {
				t.Errorf("Record.%s (%s) can hold text: decide it is not caller content, then list it", f.Name, f.Type)
			}
		case reflect.Pointer:
			nested := f.Type.Elem()
			for j := 0; j < nested.NumField(); j++ {
				switch nested.Field(j).Type.Kind() {
				case reflect.String, reflect.Slice, reflect.Map, reflect.Interface:
					if !allowed[f.Name+"."+nested.Field(j).Name] {
						t.Errorf("Record.%s.%s (%s) can hold text", f.Name, nested.Field(j).Name, nested.Field(j).Type)
					}
				}
			}
		}
	}
	verdicts := map[string]bool{"Stage": true, "Row": true, "Detector": true, "DetectorType": true, "Action": true, "Outcome": true, "FailMode": true, "Labels": true, "Slot": true, "Confidence": true}
	vt := reflect.TypeFor[guardrail.Verdict]()
	for i := 0; i < vt.NumField(); i++ {
		f := vt.Field(i)
		switch f.Type.Kind() {
		case reflect.String, reflect.Slice, reflect.Map, reflect.Interface:
			if !verdicts[f.Name] {
				t.Errorf("guardrail.Verdict.%s (%s) can hold text", f.Name, f.Type)
			}
		}
	}
}
