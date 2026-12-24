package mcp

// The fixed secrets category mirrors only the three current operations marked
// mcp_tool=True. Reading plaintext, deleting, hiding, and administration-vault
// operations remain outside the model-facing catalogue.
//
// No tool here takes or returns a secret's plaintext (#3798): a value given as
// a tool argument has already passed through the model provider and is kept in
// the conversation's history and traces. Create and update answer with a link
// to the Secrets settings form, where the person enters the value, and the
// {{secret.NAME}} reference; a call that still sends a value is refused with
// CREDENTIALS_VIA_FORM, as the builder refuses raw credentials.
const internalSecretsCategory = "secrets"

type internalSecretOperation string

const (
	internalListSecrets  internalSecretOperation = "list_secrets"
	internalCreateSecret internalSecretOperation = "create_secret"
	internalUpdateSecret internalSecretOperation = "update_secret"
)

type internalSecretToolDefinition struct {
	name        string
	description string
	permission  string
	operation   internalSecretOperation
	schema      map[string]any
}

var internalSecretToolDefinitions = []internalSecretToolDefinition{
	{
		name: "get_secrets_secrets",
		description: "List project secret names and reference placeholders without returning plaintext values. " +
			"The Main vault does not currently project legacy default-secret metadata, so is_default is false.",
		permission: "configuration.secrets.secret.list",
		operation:  internalListSecrets,
		schema: objectSchema(map[string]any{
			"project_id": guidProperty("Current project ID. The server verifies this value."),
		}, "project_id"),
	},
	{
		name: "post_secrets_secrets",
		description: "Start creating a project secret. The value is never passed to this tool: it returns a link to " +
			"the project's Secrets settings, where the person enters the value themselves, and the {{secret.NAME}} " +
			"reference to use once they have saved it. Nothing is stored by this call. Tell the person to open the " +
			"link and save the secret there; never ask them to paste the value into the conversation. A call with a " +
			"`value` argument, even null, is refused with CREDENTIALS_VIA_FORM.",
		permission: "configuration.secrets.secret.create",
		operation:  internalCreateSecret,
		schema: objectSchema(map[string]any{
			"project_id": guidProperty("Current project ID. The server verifies this value."),
			"name":       secretNameProperty("Secret name used by {{secret.NAME}} references."),
		}, "project_id", "name"),
	},
	{
		name: "put_secrets_secret",
		description: "Start replacing the value of an existing project secret. The value is never passed to this " +
			"tool: it returns a link to the project's Secrets settings, where the person enters the new value " +
			"themselves. Nothing is changed by this call and the secret keeps its name and {{secret.NAME}} " +
			"reference. Tell the person to open the link; never ask them to paste the value into the conversation. " +
			"A call with a `value` argument, even null, is refused with CREDENTIALS_VIA_FORM.",
		permission: "configuration.secrets.secret.edit",
		operation:  internalUpdateSecret,
		schema: objectSchema(map[string]any{
			"project_id": guidProperty("Current project ID. The server verifies this value."),
			"secret":     secretNameProperty("Existing secret name."),
		}, "project_id", "secret"),
	},
}

func secretNameProperty(description string) map[string]any {
	return map[string]any{
		"type": "string", "minLength": 1, "maxLength": 128,
		"pattern": "^[A-Za-z0-9_]+$", "description": description,
	}
}

func internalSecretTools() []Tool {
	tools := make([]Tool, 0, len(internalSecretToolDefinitions))
	for _, definition := range internalSecretToolDefinitions {
		tools = append(tools, Tool{
			Name:                    definition.name,
			Description:             definition.description,
			InputSchema:             definition.schema,
			internalSecretOperation: definition.operation,
			permission:              definition.permission,
		})
	}
	return tools
}
