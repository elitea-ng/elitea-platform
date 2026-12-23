package inventory

// A direct call of the facade on an `inventory_search` toolkit whose
// `inventory_toolkit` is not set (issue 4217, review point 12).
//
// The agent path refuses such a call in the provider bridge. This route is the
// web app's and an API client's: with `configuration.application_id` naming an
// `inventory_search` toolkit that points at no Inventory toolkit, the engine
// would read the graph of the search toolkit's own id and answer empty, which a
// caller reads as "nothing found". The route refuses it with the same
// registered codes and sentences as the bridge.
//
// What this guard can tell is what the project-scoped reader can: a toolkit
// the caller may not read through its folder is not told apart here, and a
// call that names one is forwarded as before (the empty answer, never a word
// about whether the toolkit exists). The agent path reads with the caller's
// visibility and covers that case.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

// searchGuardBodyLimit bounds the body the guard reads; a larger one is
// forwarded untouched.
const searchGuardBodyLimit = 4 << 20

func (s *Sources) refuseUnconfiguredSearch(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if chi.URLParam(r, "toolkit_name") != "inventory_search" || s.Expander.Toolkits == nil {
			next(w, r)
			return
		}
		project, ok := material.PathProjectID(r)
		if !ok {
			next(w, r)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, searchGuardBodyLimit+1))
		if err != nil || len(data) > searchGuardBodyLimit {
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), r.Body))
			next(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		if code, refused := s.searchRefusal(r, int32(project), data); refused {
			material.WriteError(w, http.StatusConflict, code.String()+": "+code.Sentence()+" "+code.Action())
			return
		}
		next(w, r)
	}
}

// searchRefusal answers the registered refusal for a body whose invoking
// toolkit is an `inventory_search` toolkit without a usable
// `inventory_toolkit`.
func (s *Sources) searchRefusal(r *http.Request, project int32, data []byte) (faults.Code, bool) {
	var envelope map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&envelope) != nil {
		return "", false
	}
	id, ok := material.RowIDOf(material.ObjectOf(envelope["configuration"])["application_id"])
	if !ok {
		return "", false
	}
	row, err := s.Expander.Toolkits.Get(r.Context(), project, id)
	if err != nil || !strings.EqualFold(row.Type, "inventory_search") {
		return "", false
	}
	value := material.ObjectOf(row.Settings)["inventory_toolkit"]
	if object, isObject := value.(map[string]any); isObject {
		value = object["id"]
	}
	switch typed := value.(type) {
	case nil:
		return faults.InventorySourceNotConfigured, true
	case string:
		if strings.TrimSpace(typed) == "" || strings.TrimSpace(typed) == "0" {
			return faults.InventorySourceNotConfigured, true
		}
	case float64:
		if typed == 0 {
			return faults.InventorySourceNotConfigured, true
		}
	case json.Number:
		if typed.String() == "0" {
			return faults.InventorySourceNotConfigured, true
		}
	}
	referenced, ok := material.RowIDOf(value)
	if !ok {
		return faults.InventorySourceUnavailable, true
	}
	target, err := s.Expander.Toolkits.Get(r.Context(), project, referenced)
	if err != nil || !strings.EqualFold(target.Type, "inventory") {
		// Gone, or another type: the same answer, and no word on whether a
		// toolkit the caller cannot read exists.
		return faults.InventorySourceUnavailable, true
	}
	return "", false
}
