package storage

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

func TestToolkitCallToolMaterializesSettingsAndPreservesOtherInputs(t *testing.T) {
	vault := &currentMaterializationUnsecreterStub{values: map[objectids.ProjectID]map[string]string{objectids.ProjectIDFromTestNumber(7): {"TOKEN": "redeemed"}}}
	materializer := newCurrentConfigurationsMaterializerForTest(t, vault)
	authorization := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ActorID: "00000000-0000-0000-0000-000000000042", CapabilityID: executiondomain.ToolkitCallToolCapability, SemanticRole: executiondomain.ToolkitCallToolSettingsRole}
	source := []byte(`{"id":"00000000-0000-0000-0000-000000000019","type":"github","toolkit_name":"saved","settings":{"token":"{{secret.TOKEN}}","large":9007199254740993}}`)
	result, err := materializer.MaterializeContent(context.Background(), authorization, source, 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	object, err := decodeCurrentMaterializationObject(result)
	if err != nil {
		t.Fatal(err)
	}
	settings := object["settings"].(map[string]any)
	if settings["token"] != "redeemed" || settings["large"] != json.Number("9007199254740993") {
		t.Fatal("settings redemption changed the contract")
	}
	for _, role := range []string{executiondomain.ToolkitCallToolArgumentsRole, executiondomain.ToolkitCallToolRuntimeContextRole} {
		authorization.SemanticRole = role
		raw := []byte(` {"text":"{{secret.TOKEN}}","large":9007199254740993} `)
		result, err = materializer.MaterializeContent(context.Background(), authorization, raw, 256*1024)
		if err != nil || string(result) != string(raw) {
			t.Fatalf("input %s changed: %v", role, err)
		}
	}
	if len(vault.projects) != 1 {
		t.Fatal("argument or policy content reached secret redemption")
	}
	authorization.SemanticRole = "unknown"
	if _, err = materializer.MaterializeContent(context.Background(), authorization, source, 256*1024); err == nil {
		t.Fatal("unbound role accepted")
	}
}
