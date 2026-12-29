package admin

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	secretsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

func defaultSecretsSection() map[string]any {
	return map[string]any{
		"id": "default_secrets", "order": 2, "icon": "security", "title": "Default Secrets", "description": "Control access to configured default secret names, and whether project secrets need a list of allowed hosts.",
		"access": platformConfigAccess(adminaccess.AreaPlatform),
		"fields": []map[string]any{
			{"key": "default_secret_keys", "type": "array", "items": map[string]any{"type": "string"}, "title": "Default Secret Names", "description": "Names marked as default secrets. Values remain in the project vault.", "path": "default_secret_keys", "section": "default_secrets", "default": []any{}, "maxItems": 100},
			{"key": "ignore_default_secret_api", "type": "boolean", "title": "Restrict Default Secrets", "description": "Hide default names and block their API changes unless the project secret header matches. Project permissions still apply.", "path": "ignore_default_secret_api", "section": "default_secrets", "default": false},
			{"key": "require_secret_hosts", "type": "boolean", "title": "Require Allowed Hosts For Project Secrets", "description": "Off by default: a project secret without a list of allowed hosts can go to any destination. When on, a reference to a project secret that has no list is refused wherever the value is sent to a host, and the message names the secret. Values that no host receives (a webhook signing key, the context manager flag) are not affected. A secret that has a list is used only for the hosts on it, whatever this setting is. Turning this off is recorded in the audit and raises a security signal.", "path": "require_secret_hosts", "section": "default_secrets", "default": false},
		},
	}
}

func validateDefaultSecrets(values map[string]any) string {
	if err := secretsapi.ValidateDefaultSecretPolicy(values); err != nil {
		return err.Error()
	}
	return ""
}
