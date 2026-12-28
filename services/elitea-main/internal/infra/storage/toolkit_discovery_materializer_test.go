package storage

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

func TestDiscoveryMaterializerRedeemsOnlyBoundSettings(t *testing.T) {
	vault := &currentMaterializationUnsecreterStub{values: map[objectids.ProjectID]map[string]string{objectids.ProjectIDFromTestNumber(7): {"TOKEN": "redeemed"}}}
	materializer := newCurrentConfigurationsMaterializerForTest(t, vault)
	authorization := ContentAuthorization{ResourceProjectID: "00000000-0000-0000-0000-000000000007", ToolkitType: "github", ActorID: "00000000-0000-0000-0000-000000000042", CapabilityID: domain.ToolkitAvailableToolsCapability, SemanticRole: domain.ToolkitAvailableToolsSettingsRole}
	source := []byte(`{"token":"{{secret.TOKEN}}","large":9007199254740993}`)
	result, err := materializer.MaterializeContent(context.Background(), authorization, source, 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	object, err := decodeCurrentMaterializationObject(result)
	if err != nil || object["token"] != "redeemed" || object["large"] != json.Number("9007199254740993") {
		t.Fatal("discovery settings changed")
	}
	authorization.SemanticRole = "toolkit.available_tools.runtime_context"
	result, err = materializer.MaterializeContent(context.Background(), authorization, source, 256*1024)
	if err != nil || string(result) != string(source) || len(vault.projects) != 1 {
		t.Fatal("policy content was materialized")
	}
	authorization.SemanticRole = "toolkit.call_tool.settings"
	if _, err = materializer.MaterializeContent(context.Background(), authorization, source, 256*1024); err == nil {
		t.Fatal("foreign role materialized")
	}
}
