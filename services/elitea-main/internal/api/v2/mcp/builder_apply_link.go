package mcp

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// builderEntityRoute is the web route segment that opens each builder entity's
// editor: `/app/<segment>/all/<id>` (the same shape the Skills Builder links,
// #3695).
var builderEntityRoute = map[string]string{
	"agent":    "agents",
	"pipeline": "pipelines",
	"skill":    "skills",
}

// withAppliedEntityLink adds what the chat needs to show and open the entity a
// builder_apply just created or updated (#3743): `entity_type`, `entity_id`,
// `name`, `link` and a one-line `tell_user` hint for the model. Existing keys are kept, so a caller reading the old
// body is unaffected. A result that is not a success, is not an agent,
// pipeline or skill write, is a delete, or carries no id is returned as it
// was: no link is better than a link to nothing.
func withAppliedEntityLink(res internalApplicationExecution, entityType, op string, entityID *objectids.ObjectID, name string) internalApplicationExecution {
	segment, known := builderEntityRoute[entityType]
	if !known || op == "delete" || res.status < http.StatusOK || res.status >= http.StatusMultipleChoices {
		return res
	}
	var body map[string]any
	if err := json.Unmarshal(res.body, &body); err != nil || body == nil {
		return res
	}
	var id objectids.ObjectID
	switch {
	case entityID != nil && entityID.Valid():
		id = *entityID
	default:
		// A create answers with the new row; its id is the only place it exists.
		created, ok := idArg(body["id"])
		if !ok {
			return res
		}
		id = created
	}
	// The changeset's own name wins: an update answers with its LAST sub-step,
	// which can be a version row whose `name` is the version ("base").
	if name != "" {
		body["name"] = name
	}
	body["entity_type"] = entityType
	body["entity_id"] = id.String()
	body["op"] = op
	link := "/app/" + segment + "/all/" + id.String()
	body["link"] = link
	if label, _ := body["name"].(string); label != "" {
		body["tell_user"] = "Refer to it as [" + markdownLabel(label) + "](" + link + ")."
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return res
	}
	return internalApplicationExecution{status: res.status, body: encoded}
}

// markdownLabel makes an entity name safe as the text of a markdown link: the
// characters that could close the label or open another link, and line breaks,
// become spaces.
func markdownLabel(name string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("[", " ", "]", " ", "(", " ", ")", " ").Replace(name)), " ")
}
