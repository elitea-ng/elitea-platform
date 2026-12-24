package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// internalSecretHandler is the vault handler the secrets category reads
// through. Only listing goes through it (also to check a name before handing
// out a link): create and update never write from a tool call (#3798).
type internalSecretHandler interface {
	List(http.ResponseWriter, *http.Request)
}

type internalSecretExecutor interface {
	Execute(
		context.Context,
		objectids.ProjectID,
		int64,
		internalSecretOperation,
		map[string]any,
	) (internalApplicationExecution, error)
}

type handlerInternalSecretExecutor struct {
	handler internalSecretHandler
}

func newHandlerInternalSecretExecutor(handler internalSecretHandler) internalSecretExecutor {
	if handler == nil {
		return nil
	}
	return &handlerInternalSecretExecutor{handler: handler}
}

func (executor *handlerInternalSecretExecutor) Execute(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorID int64,
	operation internalSecretOperation,
	arguments map[string]any,
) (internalApplicationExecution, error) {
	if executor == nil || executor.handler == nil {
		return internalApplicationExecution{}, errors.New("internal secret executor is unavailable")
	}
	if ctx == nil || projectID <= 0 || actorID <= 0 {
		return internalApplicationExecution{}, errors.New("internal secret request is invalid")
	}
	if err := ctx.Err(); err != nil {
		return internalApplicationExecution{}, err
	}

	actor := strconv.FormatInt(actorID, 10)
	ctx = auth.ContextWithUser(ctx, auth.User{ID: actor, UserID: actor})
	params := map[string]string{"projectID": strconv.FormatInt(projectID.Int64(), 10)}

	switch operation {
	case internalListSecrets:
		return invokeInternalHandler(ctx, http.MethodGet, nil, nil, params, executor.handler.List)
	case internalCreateSecret:
		return executor.secretEntry(ctx, params, projectID, arguments, "name", true)
	case internalUpdateSecret:
		return executor.secretEntry(ctx, params, projectID, arguments, "secret", false)
	default:
		return internalApplicationExecution{}, errors.New("unknown internal secret operation")
	}
}

func internalSecretName(arguments map[string]any, field string) (string, *internalApplicationExecution) {
	raw, present := arguments[field]
	name, ok := raw.(string)
	if !present || !ok || len(name) == 0 || len(name) > 128 {
		result, _ := internalSecretBadRequest(field + " must contain between 1 and 128 letters, digits, or underscores")
		return "", &result
	}
	for _, char := range name {
		if (char < 'A' || char > 'Z') && (char < 'a' || char > 'z') &&
			(char < '0' || char > '9') && char != '_' {
			result, _ := internalSecretBadRequest(field + " must contain between 1 and 128 letters, digits, or underscores")
			return "", &result
		}
	}
	return name, nil
}

func internalSecretBadRequest(message string) (internalApplicationExecution, error) {
	return jsonExecution(http.StatusBadRequest, map[string]any{"error": message})
}

// internalSecretListItem is the one field of a listed secret the entry check reads.
type internalSecretListItem struct {
	Name string `json:"name"`
}

// secretsSettingsLink is the web route of the project's Secrets settings, the
// form a person enters a secret's value in. `/app` is the web app's base path,
// as in the builder's entity links (builder_apply_link.go).
const secretsSettingsLink = "/app/settings/secrets"

// internalSecretEntry answers create_secret and update_secret (#3798). It
// stores nothing: it returns the link to the Secrets settings form where the
// person enters the value, and the {{secret.NAME}} reference to use once they
// have saved it. Reserving the name instead would store an empty secret that
// every {{secret.NAME}} reference would silently resolve to until the person
// came back.
//
// A call that still sends `value` is refused with CREDENTIALS_VIA_FORM before
// anything else: the value is not stored, and neither the refusal nor any
// other output repeats it. A create for a name the project already has, and a
// replace for one it does not, answer 409 and 404 with the other link, so the
// person is never sent to a form that cannot work.
func (executor *handlerInternalSecretExecutor) secretEntry(
	ctx context.Context,
	params map[string]string,
	projectID objectids.ProjectID,
	arguments map[string]any,
	field string,
	create bool,
) (internalApplicationExecution, error) {
	_, sentValue := arguments["value"]
	if sentValue {
		body := map[string]any{
			"status": "refused",
			"code":   ErrCodeCredentialsViaForm,
			"message": "Secret values are never passed to this tool, so the value was not stored. " +
				"The person enters it in the project's Secrets settings; do not ask them to paste it here.",
			"link": secretsSettingsLink + "?" + url.Values{"project_id": {strconv.FormatInt(projectID.Int64(), 10)}}.Encode(),
		}
		if name, invalid := internalSecretName(arguments, field); invalid == nil {
			body["name"] = name
			body["secret_name"] = secretReference(name)
			body["link"] = internalSecretEntryLink(projectID, name, create)
		}
		return jsonExecution(http.StatusForbidden, body)
	}
	name, result := internalSecretName(arguments, field)
	if result != nil {
		return *result, nil
	}
	listed, err := invokeInternalHandler(ctx, http.MethodGet, nil, nil, params, executor.handler.List)
	if err != nil || listed.status != http.StatusOK {
		return listed, err
	}
	var secrets []internalSecretListItem
	if err := json.Unmarshal(listed.body, &secrets); err != nil {
		return internalApplicationExecution{}, errors.New("internal secret list is unreadable")
	}
	exists := slices.ContainsFunc(secrets, func(secret internalSecretListItem) bool { return secret.Name == name })
	if create && exists {
		return jsonExecution(http.StatusConflict, map[string]any{
			"status": "exists", "name": name, "secret_name": secretReference(name),
			"message": "The project already has this secret. Use the replace tool, or open this link to replace its value.",
			"link":    internalSecretEntryLink(projectID, name, false),
		})
	}
	if !create && !exists {
		return jsonExecution(http.StatusNotFound, map[string]any{
			"status": "not_found", "name": name,
			"message": "The project has no secret with this name. Use the create tool, or open this link to create it.",
			"link":    internalSecretEntryLink(projectID, name, true),
		})
	}
	link := internalSecretEntryLink(projectID, name, create)
	reference := secretReference(name)
	tellUser := "Open [Replace secret " + name + "](" + link + ") to enter the new value of " + name +
		" in project " + strconv.FormatInt(projectID.Int64(), 10) +
		"'s Secrets settings. The value is not entered in this chat. " +
		"References to " + reference + " use the new value once it is saved."
	if create {
		tellUser = "Open [Create secret " + name + "](" + link + ") to enter its value in project " +
			strconv.FormatInt(projectID.Int64(), 10) + "'s Secrets settings. " +
			"The value is not entered in this chat. Once it is saved, refer to it as " + reference + "."
	}
	return jsonExecution(http.StatusOK, map[string]any{
		"status":      "needs_user_input",
		"stored":      false,
		"project_id":  projectID.Int64(),
		"name":        name,
		"secret_name": reference,
		"link":        link,
		"tell_user":   tellUser,
	})
}

// internalSecretEntryLink is the Secrets settings link that opens a new row
// named name (create) or shows only the existing secret name (replace).
// project_id names the project the secret belongs to: the page warns, and
// opens no pre-filled row, while another project is selected.
func internalSecretEntryLink(projectID objectids.ProjectID, name string, create bool) string {
	query := url.Values{"name": {name}, "project_id": {strconv.FormatInt(projectID.Int64(), 10)}}
	if create {
		query.Set("createSecret", "1")
	}
	return secretsSettingsLink + "?" + query.Encode()
}

// secretReference is the placeholder a secret is referenced by.
func secretReference(name string) string {
	return "{{secret." + name + "}}"
}
