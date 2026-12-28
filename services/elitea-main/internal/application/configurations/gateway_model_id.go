package configurations

import (
	"context"
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// gateway_model_id.go — the id GET /llm/v1/models lists for a catalogue model
// (issue 4291).
//
// The gateway names a model by the row's elitea_title, or by data.name when the
// title is empty. One id names ONE model there: the project's rows come before
// the platform's, and in each project the chat models come before the other
// kinds, oldest first. A later row with the same id is not listed. The
// catalogue has other rules (it merges rows by name and reads one section), so
// it asks which row holds each id and states the id on that row only. A wrong
// id would send a client's call to another model; an absent one sends none.
//
// services/elitea-llm-gateway holds the same rules (llmproxy/models.go
// queryScope and modelNames). The two modules share no code, so both run
// testdata/gateway_model_ids.json.

// GatewayModelRow is one model row the gateway reads.
type GatewayModelRow struct {
	RowID    objectids.ConfigurationID
	ListedID string
	Grant    ModelGrant
}

// NewGatewayModelRow reads the listed id and the grant off a stored row. A
// malformed data document reads as an empty one, as in the gateway.
func NewGatewayModelRow(rowID objectids.ConfigurationID, eliteaTitle string, data []byte) GatewayModelRow {
	row := GatewayModelRow{RowID: rowID, ListedID: eliteaTitle}
	var document map[string]any
	_ = json.Unmarshal(data, &document)
	if row.ListedID == "" {
		row.ListedID, _ = document["name"].(string)
	}
	row.Grant = ReadModelGrant(document)
	return row
}

// GatewayModelRowReader reads the model rows of one project that the gateway
// lists, in its order. sharedOnly limits the read to the published rows. A
// candidate repository that implements it lets the catalogue state
// gateway_model_id.
type GatewayModelRowReader interface {
	GatewayModelRows(ctx context.Context, projectID objectids.ProjectID, sharedOnly bool) ([]GatewayModelRow, error)
}

// resolveGatewayModelIDs sets GatewayModelID on the items whose own row holds
// an id. The platform's rows are read only when the catalogue offers some: the
// ids of the project's own rows do not depend on them.
func resolveGatewayModelIDs(
	ctx context.Context,
	reader GatewayModelRowReader,
	query CurrentModelCatalogQuery,
	projectItems, publicSharedItems []CurrentModelCatalogItem,
) error {
	if len(projectItems)+len(publicSharedItems) == 0 {
		return nil
	}
	type rowKey struct {
		project objectids.ProjectID
		row     objectids.ConfigurationID
	}
	listed := map[rowKey]string{}
	taken := map[string]bool{}
	claim := func(project objectids.ProjectID, rows []GatewayModelRow, granted func(ModelGrant) bool) {
		for _, row := range rows {
			if row.ListedID == "" || taken[row.ListedID] || !granted(row.Grant) {
				continue
			}
			taken[row.ListedID] = true
			listed[rowKey{project, row.RowID}] = row.ListedID
		}
	}

	own, err := reader.GatewayModelRows(ctx, query.ProjectID, false)
	if err != nil {
		return err
	}
	claim(query.ProjectID, own, func(ModelGrant) bool { return true })
	if len(publicSharedItems) > 0 {
		published, err := reader.GatewayModelRows(ctx, query.PublicProjectID, true)
		if err != nil {
			return err
		}
		claim(query.PublicProjectID, published, func(grant ModelGrant) bool { return grant.Allows(query.ProjectID) })
	}
	for _, items := range [][]CurrentModelCatalogItem{projectItems, publicSharedItems} {
		for index := range items {
			if id, ok := listed[rowKey{items[index].ProjectID, items[index].RowID}]; ok {
				items[index].GatewayModelID = &id
			}
		}
	}
	return nil
}
