package configurations

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func strVal(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// firstStrVal returns the first non-empty string value among keys. The create
// and update bodies the UI sends carry the display name under `elitea_title`
// (features/credentials/api/configurations.ts CreateConfigurationBody); `name`
// is accepted as a legacy alias. Reading `name` alone wrote every row's
// elitea_title as "" — and that column is UNIQUE, so the second configuration
// in any project failed permanently (#131).
func firstStrVal(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := strVal(m, key); value != "" {
			return value
		}
	}
	return ""
}

// configurationPathID reads the `{configID}` of the address. Text that is no
// GUID (an old number, for one) gives the empty id, which no row has, so the
// route answers as it does for a GUID that nobody has.
func configurationPathID(r *http.Request) objectids.ConfigurationID {
	id, _ := objectids.Param[objectids.ConfigurationID](chi.URLParam(r, "configID"))
	return id
}

// configurationSectionFilter builds the `AND section = ANY($n)` clause for a
// list request's `?section=` values, or an empty clause (and no arguments)
// when none were supplied — matching the legacy "no filter means everything"
// semantics. Repeated values follow Flask request.args.getlist, so
// `?section=llm&section=tts` selects both. The placeholder index is passed in
// because the surrounding queries already bind limit/offset.
func configurationSectionFilter(sections []string, placeholder int) (string, []any) {
	if len(sections) == 0 {
		return "", nil
	}
	return " AND section = ANY($" + strconv.Itoa(placeholder) + ")", []any{sections}
}

// nullableStrVal returns nil rather than "" so a COALESCE($n, column) update
// preserves the stored value for a field the request body omits, which is what
// the COALESCE was already written to do.
func nullableStrVal(value string) any {
	if value == "" {
		return nil
	}
	return value
}
