package configurations

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// MaxCurrentConfigurationIDs bounds the list of ids that one read filters by.
const MaxCurrentConfigurationIDs = 100

// ParseCurrentConfigurationIDs reads a comma-separated list of ids. Empty text means no filter.
// Text that is no id is an error: a filter that is dropped would list every row.
func ParseCurrentConfigurationIDs(raw string) ([]objectids.ConfigurationID, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.SplitN(raw, ",", MaxCurrentConfigurationIDs+1)
	if len(parts) > MaxCurrentConfigurationIDs {
		return nil, ErrInvalidCurrentConfigurationRequest
	}
	ids := make([]objectids.ConfigurationID, 0, len(parts))
	for _, part := range parts {
		id, ok := objectids.Param[objectids.ConfigurationID](strings.TrimSpace(part))
		if !ok {
			return nil, ErrInvalidCurrentConfigurationRequest
		}
		ids = append(ids, id)
	}
	return NormalizeCurrentConfigurationIDs(ids)
}

// NormalizeCurrentConfigurationIDs validates and copies IDs, retaining first occurrence order.
// Nil and empty slices both mean no filter.
func NormalizeCurrentConfigurationIDs(ids []objectids.ConfigurationID) ([]objectids.ConfigurationID, error) {
	if len(ids) > MaxCurrentConfigurationIDs {
		return nil, ErrInvalidCurrentConfigurationRequest
	}
	var result []objectids.ConfigurationID
	seen := make(map[objectids.ConfigurationID]bool, len(ids))
	for _, id := range ids {
		if !id.Valid() {
			return nil, ErrInvalidCurrentConfigurationRequest
		}
		if !seen[id] {
			seen[id] = true
			result = append(result, id)
		}
	}
	return result, nil
}
