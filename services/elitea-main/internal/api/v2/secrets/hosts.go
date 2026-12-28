package secrets

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// ActionSecretHostsChanged is the action of the config.changed event of a
// change of the list of allowed hosts of a project secret (issue 4105). The
// reasons carry the list before and after, never the value.
const ActionSecretHostsChanged = "config.secret.allowed_hosts.changed"

const (
	secretHostsResourceType = "project_secret"
	// maxAuditedHosts is how many hosts of each list the event names; the rest
	// is one count. The event holds at most 32 reasons.
	maxAuditedHosts = 14
)

var (
	hostsAuditOnce     sync.Once
	hostsAuditAppender *securityaudit.PostgresAppender
	hostsAuditErr      error
)

func secretHostsAppender() (*securityaudit.PostgresAppender, error) {
	hostsAuditOnce.Do(func() {
		hostsAuditAppender, hostsAuditErr = securityaudit.NewPostgresAppender("elitea-main")
	})
	return hostsAuditAppender, hostsAuditErr
}

// auditReasonHost writes a host entry in the grammar of a reason code: lower
// case letters, digits and "_.:-". A wildcard "*." reads "star.".
func auditReasonHost(entry string) string {
	entry = strings.NewReplacer("*", "star", "[", "", "]", "").Replace(strings.ToLower(entry))
	if len(entry) > 100 {
		entry = entry[:100]
	}
	return entry
}

// hostsChangeEvent is the audit event of a change of the list of secret name
// in project: the list before and after, as reason codes.
func hostsChangeEvent(project objectids.ProjectID, name, principal string, before, after []string) securityaudit.SecurityEvent {
	reasons := make([]string, 0, 2*maxAuditedHosts+2)
	add := func(label string, list []string) {
		for i, host := range list {
			if i == maxAuditedHosts {
				reasons = append(reasons, label+"_more:"+strconv.Itoa(len(list)-maxAuditedHosts))
				break
			}
			reasons = append(reasons, label+":"+auditReasonHost(host))
		}
		if len(list) == 0 {
			reasons = append(reasons, label+":none")
		}
	}
	add("old", before)
	add("new", after)
	return securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionSecretHostsChanged,
		Effect:       securityaudit.EffectAllow,
		Reasons:      reasons,
		PrincipalRef: principal,
		ResourceType: secretHostsResourceType,
		ResourceID:   name,
	}.InProject(uuid.UUID(project))
}

type txHookKey struct{}

// withTxHook returns a context whose hook mutateVaultByID runs in the
// transaction that writes the vault, after the write: a hook that fails rolls
// the write back.
func withTxHook(ctx context.Context, hook func(ctx context.Context, tx pgx.Tx) error) context.Context {
	return context.WithValue(ctx, txHookKey{}, hook)
}

func txHookFrom(ctx context.Context) func(ctx context.Context, tx pgx.Tx) error {
	hook, _ := ctx.Value(txHookKey{}).(func(ctx context.Context, tx pgx.Tx) error)
	return hook
}

// hostsAudit collects the list change of one request and appends it, in the
// transaction of the vault write, when the list changed.
type hostsAudit struct {
	project   objectids.ProjectID
	name      string
	principal string
	before    []string
	after     []string
	changed   bool
}

func (a *hostsAudit) record(name string, before, after []string) {
	a.name, a.before, a.after = name, slices.Clone(before), slices.Clone(after)
	a.changed = !slices.Equal(before, after)
}

func (a *hostsAudit) hook(ctx context.Context, tx pgx.Tx) error {
	if !a.changed {
		return nil
	}
	return appendHostsEvent(ctx, tx, hostsChangeEvent(a.project, a.name, a.principal, a.before, a.after))
}

// appendHostsEvent writes the event in the transaction of the vault write. A
// test replaces it.
var appendHostsEvent = func(ctx context.Context, tx pgx.Tx, event securityaudit.SecurityEvent) error {
	appender, err := secretHostsAppender()
	if err != nil {
		return err
	}
	_, err = appender.AppendRecord(ctx, tx, event)
	return err
}

// newHostsAudit starts the audit of a request of the project in the path.
func newHostsAudit(r *http.Request) *hostsAudit {
	audit := &hostsAudit{}
	if project, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID")); ok {
		audit.project = project
	}
	if user, ok := auth.UserFromContext(r.Context()); ok {
		if id, ok := user.OwningUserID(); ok {
			audit.principal = userref.Ref(id)
		}
	}
	return audit
}

// normalizeHostsBody validates the list a body carries and writes the 400.
func normalizeHostsBody(w http.ResponseWriter, raw []string) ([]string, bool) {
	hosts, err := secrethosts.NormalizeList(raw)
	if err != nil {
		apierr.WriteStatus(w, http.StatusBadRequest, "allowed_hosts: "+err.Error())
		return nil, false
	}
	return hosts, true
}

// setHosts stores a list, or removes the entry for an empty one.
func (v *vaultData) setHosts(name string, hosts []string) {
	if len(hosts) == 0 {
		delete(v.AllowedHosts, name)
		return
	}
	if v.AllowedHosts == nil {
		v.AllowedHosts = map[string][]string{}
	}
	v.AllowedHosts[name] = hosts
}

// hostsOf is the list of a name, never nil.
func (v vaultData) hostsOf(name string) []string {
	if hosts := v.AllowedHosts[name]; len(hosts) > 0 {
		return hosts
	}
	return []string{}
}

// reservedSecretNames are read by the platform itself and never sent to a
// host, so a list on them has no meaning and would only break that reader.
var reservedSecretNames = map[string]bool{SecretsHeaderValueName: true, "context_manager": true}

// refuseReservedHosts writes the 400 when a reserved name is to carry a list.
func refuseReservedHosts(w http.ResponseWriter, name string, hosts []string) bool {
	if len(hosts) == 0 || !reservedSecretNames[name] {
		return false
	}
	apierr.WriteStatus(w, http.StatusBadRequest, fmt.Sprintf("allowed_hosts: the secret %q is read by the platform and cannot have a list of allowed hosts", name))
	return true
}
