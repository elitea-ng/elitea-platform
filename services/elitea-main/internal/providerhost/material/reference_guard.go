package material

// A direct call of a provider route on a toolkit that reads another toolkit,
// when the reference is not usable (issue 4217, review point 12).
//
// The agent path refuses such a call in the provider bridge. The provider route
// is the web app's and an API client's: with `configuration.application_id`
// naming a toolkit whose reference points at nothing, the engine would read the
// graph of that toolkit's own id and answer empty, which a caller reads as
// "nothing found". The guard refuses it with the registered codes and sentences
// of the bridge.
//
// What this guard can tell is what the project-scoped reader can: a toolkit
// the caller may not read through its folder is not told apart here, and a
// call that names one is forwarded as before (the empty answer, never a word
// about whether the toolkit exists). The agent path reads with the caller's
// visibility and covers that case.

import (
	"bytes"
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// referenceGuardBodyLimit bounds the body the guard reads; a larger one is
// forwarded untouched.
const referenceGuardBodyLimit = 4 << 20

// ReferenceGuard refuses a call on a toolkit of type Family whose Field names
// no toolkit of type Target.
type ReferenceGuard struct {
	Toolkits ToolkitReader
	Family   string
	Field    string
	Target   string
	// NotConfigured answers an empty field, Unavailable one that names a
	// toolkit that is gone or of another type.
	NotConfigured faults.Code
	Unavailable   faults.Code
}

// Wrap puts the guard before next.
func (g ReferenceGuard) Wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if chi.URLParam(r, "toolkit_name") != g.Family || g.Toolkits == nil {
			next(w, r)
			return
		}
		project, ok := PathProjectID(r)
		if !ok {
			next(w, r)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, referenceGuardBodyLimit+1))
		if err != nil || len(data) > referenceGuardBodyLimit {
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), r.Body))
			next(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		if code, refused := g.refusal(r, project, data); refused {
			WriteError(w, http.StatusConflict, code.String()+": "+code.Sentence()+" "+code.Action())
			return
		}
		next(w, r)
	}
}

// nilToolkitText is the stored text of "no toolkit chosen yet".
var nilToolkitText = objectids.ToolkitID{}.String()

// refusal answers the registered refusal for a body whose invoking toolkit is
// one of the guarded family without a usable reference.
func (g ReferenceGuard) refusal(r *http.Request, project objectids.ProjectID, data []byte) (faults.Code, bool) {
	var envelope map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&envelope) != nil {
		return "", false
	}
	id, ok := RowIDOf[objectids.ToolkitID](ObjectOf(envelope["configuration"])["application_id"])
	if !ok {
		return "", false
	}
	row, err := g.Toolkits.Get(r.Context(), project, id)
	if err != nil || !strings.EqualFold(row.Type, g.Family) {
		return "", false
	}
	value := ObjectOf(row.Settings)[g.Field]
	if object, isObject := value.(map[string]any); isObject {
		value = object["id"]
	}
	switch typed := value.(type) {
	case nil:
		return g.NotConfigured, true
	case string:
		if strings.TrimSpace(typed) == "" || strings.TrimSpace(typed) == "0" || strings.TrimSpace(typed) == nilToolkitText {
			return g.NotConfigured, true
		}
	case float64:
		if typed == 0 {
			return g.NotConfigured, true
		}
	case json.Number:
		if typed.String() == "0" {
			return g.NotConfigured, true
		}
	}
	referenced, ok := RowIDOf[objectids.ToolkitID](value)
	if !ok {
		return g.Unavailable, true
	}
	target, err := g.Toolkits.Get(r.Context(), project, referenced)
	if err != nil || !strings.EqualFold(target.Type, g.Target) {
		// Gone, or another type: the same answer, and no word on whether a
		// toolkit the caller cannot read exists.
		return g.Unavailable, true
	}
	return "", false
}
