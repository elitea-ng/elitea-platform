package internaltoolgrpc

// A provider toolkit that only POINTS at another toolkit's data (#4217).
//
// An `inventory_search` toolkit reads the index of the Inventory toolkit its
// `inventory_toolkit` setting names. With that setting unset, or naming a
// toolkit that is gone or that the caller cannot read, every tool used to
// return an empty success, which an agent reads as "no such symbol" or
// "nothing calls this". The bridge refuses the call instead, before any
// provider hop, with a registered fault code and a message that names the
// field to set.
//
// ONE ANSWER FOR "GONE" AND "NOT YOURS". The caller may read the toolkit it
// invokes, but not necessarily the one it points at, so the two cases (and a
// pointed-at row of another type) carry the same code, the same text and the
// same status: the refusal never says whether a toolkit the caller cannot
// read exists.

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/platformcall"
)

// toolkitReference describes one provider toolkit type that points at the
// toolkit holding its data.
type toolkitReference struct {
	// field is the setting that names the pointed-at toolkit.
	field string
	// targetTypes are the (lower-case) types the pointed-at row may have.
	targetTypes []string
	// notConfigured and unavailable are the registered refusals.
	notConfigured, unavailable faults.Code
}

// providerReferences is the table, by the invoking toolkit's type.
var providerReferences = map[string]toolkitReference{
	"inventory_search": {
		field:         "inventory_toolkit",
		targetTypes:   []string{"inventory"},
		notConfigured: faults.InventorySourceNotConfigured,
		unavailable:   faults.InventorySourceUnavailable,
	},
}

// referenceRefusal is the gRPC refusal for a fault code: the code first (as
// the governed refusal does), then its sentence and the action, which names
// the field.
func referenceRefusal(code faults.Code) error {
	return status.Error(codes.FailedPrecondition, code.String()+": "+code.Sentence()+" "+code.Action())
}

// referencedToolkitID reads a toolkit reference setting: an id, or the
// object a facade expanded it to (`{"id": …}`). set is false for an unset
// value (absent, null, empty, zero); a set value that is not a toolkit id
// reports ok=false with set=true.
func referencedToolkitID(value any) (id int64, set, ok bool) {
	if object, isObject := value.(map[string]any); isObject {
		value = object["id"]
	}
	var text string
	switch typed := value.(type) {
	case nil:
		return 0, false, false
	case json.Number:
		text = typed.String()
	case float64:
		text = strconv.FormatFloat(typed, 'f', -1, 64)
	case string:
		text = strings.TrimSpace(typed)
	default:
		return 0, true, false
	}
	if text == "" || text == "0" {
		return 0, false, false
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil || parsed <= 0 || parsed > 1<<31-1 {
		return 0, true, false
	}
	return parsed, true, true
}

// checkReference refuses a call on a toolkit whose pointed-at toolkit is not
// set, or is gone, or that the caller may not read. The pointed-at row is
// read the way the web app reads it: in process, through the public handler
// (or the governed one) with the caller's bearer, so access is decided
// where it is decided for every other read.
func (s *Server) checkReference(ctx context.Context, projectID objectids.ProjectID, ownID string, toolkit providerToolkit) error {
	reference, pointsAtAnother := providerReferences[toolkit.Type]
	if !pointsAtAnother {
		return nil
	}
	target, set, ok := referencedToolkitID(toolkit.settings()[reference.field])
	if !set {
		return referenceRefusal(reference.notConfigured)
	}
	if own, err := strconv.ParseInt(ownID, 10, 64); !ok || (err == nil && own == target) {
		return referenceRefusal(reference.unavailable)
	}
	path := "/api/v2/elitea_core/tool/prompt_lib/" + projectID.String() + "/" + strconv.FormatInt(target, 10)
	request, err := platformcall.NewRequest(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	writer := platformcall.NewBuffer(maxAnswerBytes)
	if err := s.serveProvider(ctx, writer, request); err != nil {
		return err
	}
	switch {
	case platformcall.Success(writer.Status()):
	case writer.Status() == http.StatusNotFound, writer.Status() == http.StatusForbidden,
		writer.Status() == http.StatusBadRequest:
		return referenceRefusal(reference.unavailable)
	default:
		return refuse(ctx, writer.Status(), writer.Body())
	}
	if writer.TooLarge() {
		return referenceRefusal(reference.unavailable)
	}
	var row struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(writer.Body(), &row); err != nil {
		return status.Error(codes.Internal, "the toolkit answer is not JSON")
	}
	for _, accepted := range reference.targetTypes {
		if strings.EqualFold(row.Type, accepted) {
			return nil
		}
	}
	return referenceRefusal(reference.unavailable)
}
