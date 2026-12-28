package platformconfig

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SectionDefaultSecrets is the section of the Secrets settings.
const SectionDefaultSecrets = "default_secrets"

// KeyRequireSecretHosts makes a project secret need a list of allowed hosts:
// a reference to one without a list is refused (issue 4105). Off by default.
const KeyRequireSecretHosts = "require_secret_hosts"

// ErrRequireSecretHostsInvalid is the answer for a stored value that is not a
// boolean. It is a refusal, never "off".
var ErrRequireSecretHostsInvalid = errors.New("the setting require_secret_hosts is not a boolean")

// RequireSecretHostsFromValues is the configured setting, off when the key is
// absent, an error when it is present and not a boolean.
func RequireSecretHostsFromValues(values Values) (bool, error) {
	raw, present := values[KeyRequireSecretHosts]
	if !present {
		return false, nil
	}
	flag, ok := raw.(bool)
	if !ok {
		return false, ErrRequireSecretHostsInvalid
	}
	return flag, nil
}

// LoadRequireSecretHosts reads the setting through the pool. A database
// without the platform_config table answers off, because it holds no setting.
// A failed read is an error: the caller refuses.
func LoadRequireSecretHosts(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	if pool == nil {
		return false, errors.New("the setting require_secret_hosts has no storage")
	}
	query := func(ctx context.Context, sql string, args ...any) (Rows, error) {
		return pool.Query(ctx, sql, args...)
	}
	present, err := tableExists(ctx, query, "centry.platform_config")
	if err != nil {
		return false, err
	}
	if !present {
		return false, nil
	}
	values, err := LoadVia(ctx, query, SectionDefaultSecrets)
	if err != nil {
		return false, err
	}
	return RequireSecretHostsFromValues(values)
}

// RequireSecretHostsChange is the setting before and after a save of the
// section: prior is the stored section, saved the keys the save carries. A
// stored value that is not a boolean counts as on before the save, because the
// resolver refuses on it. It is the one place that measures the change: the
// route, the plan and the audit event ask it, so none can disagree on whether a
// save turns the requirement off.
func RequireSecretHostsChange(prior Values, saved map[string]any) (before, after bool, err error) {
	before, err = RequireSecretHostsFromValues(prior)
	if err != nil {
		before = true
	}
	merged := Values{}
	for key, value := range prior {
		merged[key] = value
	}
	for key, value := range saved {
		merged[key] = value
	}
	after, err = RequireSecretHostsFromValues(merged)
	return before, after, err
}

// RequireSecretHostsTurnedOff says whether a save turns the requirement from
// on to off. This is the weakening direction.
func RequireSecretHostsTurnedOff(prior Values, saved map[string]any) (bool, error) {
	before, after, err := RequireSecretHostsChange(prior, saved)
	if err != nil {
		return false, err
	}
	return before && !after, nil
}
