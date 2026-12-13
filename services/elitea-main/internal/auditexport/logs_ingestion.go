package auditexport

// The Azure Monitor Logs Ingestion API as a webhook target (ADR-0058
// section 6, the Microsoft Sentinel recipe, story E4.11, issue 2398).
//
// A Logs Ingestion target is a webhook URL on a data collection endpoint
// (a host under ingest.monitor.azure.com) of the form
//
//	https://<endpoint>/dataCollectionRules/<rule immutable id>/streams/<stream>
//
// One helper, logsIngestionTarget, says whether a target is one, and both
// the definition check and the request URL read it, so they cannot drift:
//
//   - the definition check requires options.dataCollectionRuleId and
//     options.entraTenantId (the ids an allowlist entry pins, E4.2), and
//     authMode oauth2_client_credentials with an Entra ID token endpoint
//     (login.microsoftonline.com/<tenant>/...), the only tokens Azure
//     Monitor accepts. It refuses a rule id that is not the URL's and a
//     tenant that is not the token endpoint's: the pin is then a fact
//     about where the batch and the credential go, not a label beside
//     them. On any other target the two options are refused, never
//     silently ignored;
//   - the API requires the query api-version. A target never carries a
//     query (a token there would be stored in clear), so the sink adds
//     api-version=LogsIngestionAPIVersion to the request URL itself.
//
// Only the public Azure cloud is recognised: an endpoint of a sovereign
// cloud (ingest.monitor.azure.us, ingest.monitor.azure.cn) is not a Logs
// Ingestion target here, so the recipe page states that limit.

import (
	"net/url"
	"strings"
)

// LogsIngestionAPIVersion is the api-version the sink sends to the Logs
// Ingestion API.
const LogsIngestionAPIVersion = "2023-01-01"

// entraLoginHost is the Entra ID token endpoint host whose first path
// segment is the tenant (login.microsoftonline.com/<tenant>/oauth2/v2.0/token).
const entraLoginHost = "login.microsoftonline.com"

// maxLogsIngestionIDLength bounds the two pinned ids.
const maxLogsIngestionIDLength = 128

// isLogsIngestionHost reports whether host is the Logs Ingestion API's
// domain or under it.
func isLogsIngestionHost(host string) bool {
	return host == logsIngestionSuffix || strings.HasSuffix(host, "."+logsIngestionSuffix)
}

// logsIngestionTarget reports whether a sink of typ sends target to the
// Logs Ingestion API.
func logsIngestionTarget(typ, target string) bool {
	if typ != SinkTypeWebhook {
		return false
	}
	host, err := targetHost(typ, target)
	return err == nil && isLogsIngestionHost(host)
}

// logsIngestionRuleID is the data collection rule id of a Logs Ingestion
// URL's path, "" when the path is not /dataCollectionRules/<id>/streams/<stream>.
func logsIngestionRuleID(target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "dataCollectionRules" || parts[2] != "streams" || parts[1] == "" || parts[3] == "" {
		return ""
	}
	return parts[1]
}

// entraTokenTenant is the tenant of an Entra ID token endpoint URL, and
// whether the URL is one.
func entraTokenTenant(tokenURL string) (string, bool) {
	u, err := url.Parse(tokenURL)
	if err != nil || !strings.EqualFold(u.Hostname(), entraLoginHost) {
		return "", false
	}
	tenant, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	return tenant, true
}

// checkLogsIngestion checks the two pinned ids of def against its target.
// Errors name the option, never a value.
func checkLogsIngestion(def *SinkDefinition) error {
	_, hasRule := def.Options[OptionDataCollectionRuleID]
	_, hasTenant := def.Options[OptionEntraTenantID]
	if !logsIngestionTarget(def.Type, def.Target) {
		if hasRule || hasTenant {
			return definitionError("options.%s and options.%s are options of a Logs Ingestion API target (a host under %s) only", OptionDataCollectionRuleID, OptionEntraTenantID, logsIngestionSuffix)
		}
		return nil
	}
	rule := optionString(def.Options, OptionDataCollectionRuleID)
	tenant := optionString(def.Options, OptionEntraTenantID)
	for _, kv := range [][2]string{{OptionDataCollectionRuleID, rule}, {OptionEntraTenantID, tenant}} {
		key, v := kv[0], kv[1]
		if v == "" || len(v) > maxLogsIngestionIDLength || !validFieldValue(v) || strings.ContainsAny(v, "/?#") {
			return definitionError("options.%s is required for a Logs Ingestion API target: 1 to %d printable characters", key, maxLogsIngestionIDLength)
		}
	}
	path := logsIngestionRuleID(def.Target)
	if path == "" {
		return definitionError("url of a Logs Ingestion API target must be https://<endpoint>/dataCollectionRules/<rule id>/streams/<stream>, without api-version (the sink adds it)")
	}
	if path != rule {
		return definitionError("options.%s is not the data collection rule id of the url", OptionDataCollectionRuleID)
	}
	if def.AuthMode != AuthModeOAuth2 {
		return definitionError("a Logs Ingestion API target takes authMode %s: Azure Monitor accepts only Entra ID tokens", AuthModeOAuth2)
	}
	got, entra := entraTokenTenant(optionString(def.Options, OptionOAuth2TokenURL))
	if !entra {
		return definitionError("options.%s of a Logs Ingestion API target must be an Entra ID token endpoint (https://%s/<tenant>/oauth2/v2.0/token)", OptionOAuth2TokenURL, entraLoginHost)
	}
	if !strings.EqualFold(got, tenant) {
		return definitionError("options.%s is not the tenant of options.%s", OptionEntraTenantID, OptionOAuth2TokenURL)
	}
	return nil
}

// logsIngestionQuery is the query a webhook adds to its target's URL: for
// a Logs Ingestion target the api-version the API requires, "" otherwise.
// The sink reads it once, when it is built.
func logsIngestionQuery(target string) string {
	if !logsIngestionTarget(SinkTypeWebhook, target) {
		return ""
	}
	return url.Values{"api-version": {LogsIngestionAPIVersion}}.Encode()
}

// withQuery is target with query added. A target already holding a query
// (a checked one never does) is sent as it is, never with a second one.
func withQuery(target, query string) string {
	if query == "" {
		return target
	}
	u, err := url.Parse(target)
	if err != nil || u.RawQuery != "" || u.ForceQuery {
		return target
	}
	u.RawQuery = query
	return u.String()
}
