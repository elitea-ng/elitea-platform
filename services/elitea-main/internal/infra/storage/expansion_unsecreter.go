package storage

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialuse"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
)

const (
	maxCurrentUnsecretDepth      = configurationapp.MaxCurrentExpansionDepth
	maxCurrentUnsecretNodes      = configurationapp.MaxCurrentExpansionNodes
	maxCurrentUnsecretReferences = configurationapp.MaxCurrentExpansionNodes
	maxCurrentUnsecretOutput     = configurationapp.MaxCurrentExpansionStringBytes
	maxCurrentUnsecretNameBytes  = configurationapp.MaxCurrentExpansionIdentifierLength
	maxCurrentUnsecretValueBytes = 256 * 1024
)

var (
	ErrCurrentUnsecretRejected    = errors.New("current secret expansion rejected")
	ErrCurrentUnsecretUnavailable = errors.New("current secret expansion unavailable")
	currentSecretPlaceholder      = regexp.MustCompile(`\{\{secret\.([A-Za-z0-9_]+)\}\}`)
)

// CurrentVaultUnsecreter resolves current {{secret.NAME}} placeholders from
// the configuration owner's vault. It performs exact-name lookups only and
// never enumerates vault contents.
type CurrentVaultUnsecreter struct {
	vaults SecretVaultLoader
	// projectOnly disables the admin-vault fallback. See
	// NewCurrentProjectVaultUnsecreter.
	projectOnly bool
	// requireHosts answers whether a project secret must carry a list of
	// allowed hosts (the administrator setting of issue 4105). nil: it need not.
	requireHosts HostsRequirement
}

// HostsRequirement reads the administrator setting "a project secret needs a
// list of allowed hosts". An error is a refusal, never "not required".
type HostsRequirement = secrethosts.Requirement

// WithHostsRequirement returns the unsecreter with the setting reader set. It
// keeps the fallback mode of u.
func (u *CurrentVaultUnsecreter) WithHostsRequirement(requirement HostsRequirement) *CurrentVaultUnsecreter {
	owned := *u
	owned.requireHosts = requirement
	return &owned
}

// boundLookup is what a vault offers that answers a secret with a list of
// allowed hosts (centrysecrets.Vault). A vault without it holds no list.
type boundLookup interface {
	LookupBound(string) (centrysecrets.Secret, error)
}

func NewCurrentVaultUnsecreter(vaults SecretVaultLoader) (*CurrentVaultUnsecreter, error) {
	if vaults == nil {
		return nil, errors.New("current secret vault loader is required")
	}
	return &CurrentVaultUnsecreter{vaults: vaults}, nil
}

// NewCurrentProjectVaultUnsecreter is NewCurrentVaultUnsecreter without the
// admin-vault fallback: a name the configuration owner's vault does not hold
// stays its placeholder.
//
// It exists for PROVENANCE, not for execution (#1286). Main's OAuth proxy
// resolves a toolkit twice, once with each unsecreter, and a value that
// differs between the two was assembled from a global (admin) secret. Such a
// value must not follow a token endpoint the toolkit's editor chose.
func NewCurrentProjectVaultUnsecreter(vaults SecretVaultLoader) (*CurrentVaultUnsecreter, error) {
	unsecreter, err := NewCurrentVaultUnsecreter(vaults)
	if err != nil {
		return nil, err
	}
	unsecreter.projectOnly = true
	return unsecreter, nil
}

// Unsecret returns an owned copy. Project regular values override project
// hidden values through SecretVault.Lookup; project misses fall back only to
// admin regular values. Missing names remain as their original placeholders.
func (u *CurrentVaultUnsecreter) Unsecret(
	ctx context.Context,
	configurationProjectID objectids.ProjectID,
	data map[string]any,
) (map[string]any, error) {
	if ctx == nil || !configurationProjectID.Valid() {
		return nil, ErrCurrentUnsecretRejected
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if data == nil {
		return nil, nil
	}

	walker := currentUnsecretWalker{
		ctx:         ctx,
		vaults:      u.vaults,
		projectOnly: u.projectOnly,
		projectID:   configurationProjectID,
		resolved:    make(map[string]currentSecretResolution),
	}
	value, err := walker.clone(data, 0)
	if err != nil {
		return nil, err
	}
	result := value.(map[string]any)
	if err := walker.enforceHosts(data, result, u.requireHosts); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maxCurrentUnsecretOutput {
		clearContentBytes(encoded)
		return nil, ErrCurrentUnsecretRejected
	}
	clearContentBytes(encoded)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// The credential inventory's last use of each secret resolved
	// (ADR-0044 decision 5): coalesced in memory, never a statement here.
	uses := credentialuse.Default()
	for name, resolution := range walker.resolved {
		if resolution.found {
			uses.Touch(credentialuse.KindToolkitSecret, ToolkitSecretCredentialID(walker.projectID, name), walker.projectID)
		}
	}
	return result, nil
}

// ToolkitSecretCredentialID is the inventory id of a vault secret a
// toolkit names: "<project id>:<secret name>".
func ToolkitSecretCredentialID(projectID objectids.ProjectID, name string) string {
	return idforms.ToolkitSecretKey(projectID.String(), name)
}

type currentSecretResolution struct {
	value string
	found bool
	// hosts is the list of allowed hosts of the secret; empty: none.
	hosts []string
	// fromProject is set for a secret the project's own vault held.
	fromProject bool
}

type currentUnsecretWalker struct {
	ctx           context.Context
	vaults        SecretVaultLoader
	projectOnly   bool
	projectID     objectids.ProjectID
	projectVault  SecretVault
	projectLoaded bool
	adminVault    SecretVault
	adminLoaded   bool
	resolved      map[string]currentSecretResolution
	// key is the settings field whose value is being read; usedAt lists, per
	// secret, the fields that referenced it.
	key         string
	usedAt      map[string][]string
	nodes       int
	references  int
	outputBytes int
}

func (w *currentUnsecretWalker) clone(value any, depth int) (any, error) {
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	if depth > maxCurrentUnsecretDepth {
		return nil, ErrCurrentUnsecretRejected
	}

	switch value := value.(type) {
	case map[string]any:
		if err := w.addContainer(len(value)); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		cloned := make(map[string]any, len(value))
		outer := w.key
		for _, key := range keys {
			if err := w.addOutputBytes(len(key)); err != nil {
				return nil, err
			}
			w.key = key
			item, err := w.clone(value[key], depth+1)
			w.key = outer
			if err != nil {
				return nil, err
			}
			cloned[key] = item
		}
		return cloned, nil
	case []any:
		if err := w.addContainer(len(value)); err != nil {
			return nil, err
		}
		cloned := make([]any, len(value))
		for index := range value {
			item, err := w.clone(value[index], depth+1)
			if err != nil {
				return nil, err
			}
			cloned[index] = item
		}
		return cloned, nil
	case string:
		if err := w.addNode(); err != nil {
			return nil, err
		}
		return w.replace(value)
	case json.Number:
		if err := w.addNode(); err != nil {
			return nil, err
		}
		if err := w.addOutputBytes(len(value)); err != nil {
			return nil, err
		}
		return value, nil
	case nil, bool,
		float32, float64,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		if err := w.addNode(); err != nil {
			return nil, err
		}
		return value, nil
	default:
		return nil, ErrCurrentUnsecretRejected
	}
}

type currentStringReplacement struct {
	start int
	end   int
	value string
}

func (w *currentUnsecretWalker) replace(value string) (string, error) {
	replacements := make([]currentStringReplacement, 0)
	cursor := 0
	outputLength := 0
	for cursor < len(value) {
		match := currentSecretPlaceholder.FindStringSubmatchIndex(value[cursor:])
		if match == nil {
			break
		}
		start := cursor + match[0]
		end := cursor + match[1]
		nameStart := cursor + match[2]
		nameEnd := cursor + match[3]
		if err := w.addReference(); err != nil {
			return "", err
		}
		name := value[nameStart:nameEnd]
		if len(name) > maxCurrentUnsecretNameBytes {
			return "", ErrCurrentUnsecretRejected
		}
		resolution, err := w.resolve(name)
		if err != nil {
			return "", err
		}
		if w.usedAt == nil {
			w.usedAt = map[string][]string{}
		}
		w.usedAt[name] = append(w.usedAt[name], w.key)
		replacement := value[start:end]
		if resolution.found {
			replacement = resolution.value
		}
		if !boundedCurrentUnsecretSum(&outputLength, start-cursor) ||
			!boundedCurrentUnsecretSum(&outputLength, len(replacement)) {
			return "", ErrCurrentUnsecretRejected
		}
		replacements = append(replacements, currentStringReplacement{
			start: start,
			end:   end,
			value: replacement,
		})
		cursor = end
	}
	if len(replacements) == 0 {
		if err := w.addOutputBytes(len(value)); err != nil {
			return "", err
		}
		return value, nil
	}
	if !boundedCurrentUnsecretSum(&outputLength, len(value)-cursor) {
		return "", ErrCurrentUnsecretRejected
	}
	if err := w.addOutputBytes(outputLength); err != nil {
		return "", err
	}

	var result strings.Builder
	result.Grow(outputLength)
	cursor = 0
	for _, replacement := range replacements {
		result.WriteString(value[cursor:replacement.start])
		result.WriteString(replacement.value)
		cursor = replacement.end
	}
	result.WriteString(value[cursor:])
	return result.String(), nil
}

func (w *currentUnsecretWalker) resolve(name string) (currentSecretResolution, error) {
	if err := w.ctx.Err(); err != nil {
		return currentSecretResolution{}, err
	}
	if resolution, ok := w.resolved[name]; ok {
		return resolution, nil
	}

	projectVault, err := w.loadProjectVault()
	if err != nil {
		return currentSecretResolution{}, err
	}
	var secret centrysecrets.Secret
	if bound, ok := projectVault.(boundLookup); ok {
		secret, err = bound.LookupBound(name)
	} else {
		secret, err = projectVault.Lookup(name)
	}
	if err == nil {
		resolution, cacheErr := w.cacheSecret(name, secret)
		if cacheErr == nil {
			resolution.fromProject = true
			resolution.hosts = secret.AllowedHosts
			w.resolved[name] = resolution
		}
		return resolution, cacheErr
	}
	if contextErr := w.ctx.Err(); contextErr != nil {
		return currentSecretResolution{}, contextErr
	}
	if !errors.Is(err, centrysecrets.ErrSecretNotFound) {
		return currentSecretResolution{}, currentUnsecretDependencyError(w.ctx, err)
	}
	if w.projectOnly {
		resolution := currentSecretResolution{}
		w.resolved[name] = resolution
		return resolution, nil
	}

	adminVault, err := w.loadAdminVault()
	if err != nil {
		return currentSecretResolution{}, err
	}
	secret, err = adminVault.LookupRegular(name)
	if err == nil {
		return w.cacheSecret(name, secret)
	}
	if errors.Is(err, centrysecrets.ErrSecretBound) {
		// A global secret with a list of allowed hosts is read nowhere that
		// can check the list: the refusal names the secret.
		return currentSecretResolution{}, &secrethosts.Refusal{Secret: name, Kind: secrethosts.KindNoDestination}
	}
	if contextErr := w.ctx.Err(); contextErr != nil {
		return currentSecretResolution{}, contextErr
	}
	if !errors.Is(err, centrysecrets.ErrSecretNotFound) {
		return currentSecretResolution{}, currentUnsecretDependencyError(w.ctx, err)
	}
	resolution := currentSecretResolution{}
	w.resolved[name] = resolution
	return resolution, nil
}

func (w *currentUnsecretWalker) loadProjectVault() (SecretVault, error) {
	if w.projectLoaded {
		return w.projectVault, nil
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	vault, err := w.vaults.LoadProjectVault(w.ctx, w.projectID)
	if err != nil || vault == nil {
		return nil, currentUnsecretDependencyError(w.ctx, err)
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	w.projectVault = vault
	w.projectLoaded = true
	return vault, nil
}

func (w *currentUnsecretWalker) cacheSecret(
	name string,
	secret centrysecrets.Secret,
) (currentSecretResolution, error) {
	if err := w.ctx.Err(); err != nil {
		return currentSecretResolution{}, err
	}
	if len(secret.Value) > maxCurrentUnsecretValueBytes {
		return currentSecretResolution{}, ErrCurrentUnsecretRejected
	}
	resolution := currentSecretResolution{value: secret.Value, found: true}
	w.resolved[name] = resolution
	return resolution, nil
}

func (w *currentUnsecretWalker) loadAdminVault() (SecretVault, error) {
	if w.adminLoaded {
		return w.adminVault, nil
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	vault, err := w.vaults.LoadAdminVault(w.ctx)
	if err != nil || vault == nil {
		return nil, currentUnsecretDependencyError(w.ctx, err)
	}
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	w.adminVault = vault
	w.adminLoaded = true
	return vault, nil
}

func (w *currentUnsecretWalker) addContainer(entries int) error {
	if entries < 0 || entries > maxCurrentUnsecretNodes-w.nodes-1 {
		return ErrCurrentUnsecretRejected
	}
	w.nodes++
	return nil
}

func (w *currentUnsecretWalker) addNode() error {
	if w.nodes >= maxCurrentUnsecretNodes {
		return ErrCurrentUnsecretRejected
	}
	w.nodes++
	return nil
}

func (w *currentUnsecretWalker) addReference() error {
	if w.references >= maxCurrentUnsecretReferences {
		return ErrCurrentUnsecretRejected
	}
	w.references++
	return nil
}

func (w *currentUnsecretWalker) addOutputBytes(count int) error {
	if count < 0 || count > maxCurrentUnsecretOutput-w.outputBytes {
		return ErrCurrentUnsecretRejected
	}
	w.outputBytes += count
	return nil
}

func boundedCurrentUnsecretSum(total *int, count int) bool {
	if count < 0 || count > maxCurrentUnsecretOutput-*total {
		return false
	}
	*total += count
	return true
}

func currentUnsecretDependencyError(ctx context.Context, err error) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return ErrCurrentUnsecretUnavailable
}

var _ configurationapp.CurrentExpansionUnsecreter = (*CurrentVaultUnsecreter)(nil)

// enforceHosts applies the lists of allowed hosts (issue 4105) to the document
// that was just expanded. It runs after the expansion, so an address that
// itself comes from a secret is read as the value it has.
//
//   - A project secret with no list is used as before, unless the
//     administrator setting requires one.
//   - A secret with a list is used only when the document names where it goes
//     (secrethosts.Declare for its type, the destinations the caller or the
//     enclosing toolkit gave, and every address found in the document) and
//     every one of them is on the list.
//
// Every refusal is a *secrethosts.Refusal that names the secret, and the host
// when stored (the document before the expansion) holds it as plain text.
func (w *currentUnsecretWalker) enforceHosts(stored, result map[string]any, requirement HostsRequirement) error {
	var bound, unbound []string
	for name, resolution := range w.resolved {
		if !resolution.found || !resolution.fromProject {
			continue
		}
		if len(resolution.hosts) > 0 {
			bound = append(bound, name)
		} else {
			unbound = append(unbound, name)
		}
	}
	sort.Strings(bound)
	sort.Strings(unbound)
	if len(unbound) > 0 && requirement != nil {
		required, err := requirement(w.ctx)
		if err != nil {
			if contextErr := w.ctx.Err(); contextErr != nil {
				return contextErr
			}
			return &secrethosts.Refusal{Secret: unbound[0], Kind: secrethosts.KindUnreadable}
		}
		if required {
			return &secrethosts.Refusal{Secret: unbound[0], Kind: secrethosts.KindListRequired}
		}
	}
	if len(bound) == 0 {
		return nil
	}
	fields := secrethosts.FieldDestinationsFrom(w.ctx)
	// destinations of the whole document, read once and only when a secret
	// is used somewhere that has no destination of its own.
	var general []string
	var generalErr error
	generalRead := false
	readGeneral := func(name string) ([]string, error) {
		if generalRead {
			return general, generalErr
		}
		generalRead = true
		scope, hasScope := secrethosts.ScopeFrom(w.ctx)
		if !hasScope || scope.Refuse {
			generalErr = &secrethosts.Refusal{Secret: name, Kind: secrethosts.KindNoDestination, Type: scope.Type}
			return nil, generalErr
		}
		var declared []string
		if !scope.Complete {
			hosts, kind := secrethosts.Declare(scope.Type, result)
			if kind != secrethosts.DeclHosts {
				generalErr = &secrethosts.Refusal{Secret: name, Kind: secrethosts.KindNoDestination, Type: scope.Type}
				return nil, generalErr
			}
			declared = hosts
		}
		declared = append(declared, scope.Inherited...)
		scanned := append(secrethosts.DestinationsIn(result), secrethosts.DestinationsFrom(w.ctx)...)
		general = secrethosts.Merge(declared, scanned)
		if len(general) == 0 {
			generalErr = &secrethosts.Refusal{Secret: name, Kind: secrethosts.KindNoDestination, Type: scope.Type}
			return nil, generalErr
		}
		return general, nil
	}
	for _, name := range bound {
		var destinations []string
		needsGeneral := len(w.usedAt[name]) == 0
		for _, key := range w.usedAt[name] {
			if own, ok := fields[key]; ok {
				destinations = append(destinations, own...)
			} else {
				needsGeneral = true
			}
		}
		if needsGeneral {
			list, err := readGeneral(name)
			if err != nil {
				return err
			}
			destinations = append(destinations, list...)
		}
		if err := secrethosts.Check(name, w.resolved[name].hosts, destinations); err != nil {
			return secrethosts.NamePlainHostOnly(w.ctx, stored, err)
		}
	}
	return nil
}
