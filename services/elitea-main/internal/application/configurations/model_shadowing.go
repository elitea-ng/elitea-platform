package configurations

import "github.com/elitea-ng/elitea-platform/libs/go/objectids"

// model_shadowing.go — which catalogue model the gateway never uses (issue
// 4905).
//
// Two model rows can carry one name. The gateway uses one of them and none of
// the others: its resolver decides, and elitea-main does not work the order
// out (gateway_model_id.go keeps a copy of the rule for another purpose, and
// the shared corpus tests keep both honest). This file only writes down what
// the gateway answered.

// ModelShadow names the model row that holds an item's name instead of the
// item. It is served as shadowed_by.
type ModelShadow struct {
	// Name is the catalogue name of the winning item.
	Name string `json:"name"`
	// Shared says the winner is a row the platform published, not one of the
	// project's own.
	Shared bool `json:"shared"`
}

// ApplyModelShadowing sets ShadowedBy on each item whose row the gateway never
// uses. shadowed maps a losing row's id to the id of the row that wins.
//
// Only a winner the caller's own catalogue lists is named: a row the caller may
// not see is never named, and an item whose winner is not listed gets no mark
// (the same as no answer). An item with no row id gets none either.
func ApplyModelShadowing(items []CurrentModelCatalogItem, shadowed map[objectids.ConfigurationID]objectids.ConfigurationID) {
	if len(shadowed) == 0 {
		return
	}
	byRow := make(map[objectids.ConfigurationID]int, len(items))
	for index := range items {
		if items[index].RowID.Valid() {
			byRow[items[index].RowID] = index
		}
	}
	for index := range items {
		winnerRow, lost := shadowed[items[index].RowID]
		if !lost || !items[index].RowID.Valid() {
			continue
		}
		winner, listed := byRow[winnerRow]
		if !listed || winner == index {
			continue
		}
		items[index].ShadowedBy = &ModelShadow{Name: items[winner].Name, Shared: items[winner].Shared}
	}
}
