package material

// One toolkit's invoke rewrite, as data.
//
// A provider's toolkits do not all reference the same thing. DeepWiki's
// three are the whole range, and they arrived one at a time: `Wikis` names
// a code toolkit in the body; `wikis_query` names a Wikis TOOLKIT whose own
// stored code toolkit is what must be expanded; `wiki_query` names nothing
// at all, because what it reads is the project's artifact bucket. Three
// rewrites hand-written per provider is three places for the callback block
// to be forgotten — and forgetting it is not visible: the body forwards, the
// provider gets no bearer, and the failure surfaces as a wiki that will not
// load.
//
// So the SHAPE is here and the NAMES stay with the facade. What a provider
// supplies is which parameter carries the reference, which of its own
// toolkit types may own one, and how to turn one id into material. What it
// cannot supply, or skip, is the order: narrow the project, resolve, expand,
// and mint LAST — a token minted before the step that refuses is a
// credential issued for work that never happened.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// Expansion turns one reference id into the material the provider receives.
//
// `owner` is the settings of the toolkit ROW the reference came out of, and
// nil when the client named the reference directly; `parameters` is the
// body's own toolkit-level configuration, which is where a client-chosen
// repository and branch travel.
type Expansion func(
	ctx context.Context, project objectids.ProjectID, reference objectids.ConfigurationID,
	owner map[string]any, parameters map[string]json.RawMessage,
) (any, error)

// Owner describes a reference a toolkit ROW stores rather than one the body
// names. It is what stops a query toolkit from being a way to expand any
// configuration in the project: the only id reachable through a toolkit is
// the one that toolkit itself saved.
type Owner struct {
	Toolkits ToolkitReader
	// Types are the toolkit types that may own a reference.
	Types []string
	// Keys are the settings keys the inner reference may be under, in
	// precedence order.
	Keys []string
}

// ReferenceRewriter rewrites one invoke body: expand at most one reference,
// then mint the callback grant and write the llm_settings block.
type ReferenceRewriter struct {
	// Provider names the app in the grant's description.
	Provider string
	// Field is the parameter carrying the reference. Empty means the
	// toolkit names none, and the rewrite is the callback block alone.
	Field string
	// Aliases are older spellings of Field that user data still carries.
	// They are DELETED from the forwarded body once the modern one is
	// expanded: a bare id left behind is a reference the caller still
	// controls, next to material the facade chose.
	Aliases []string
	// Output is where the expanded value lands.
	Output string
	// Owner, when set, reads the reference out of a toolkit row instead of
	// out of the body.
	Owner *Owner
	// Expand is the provider's own expansion.
	Expand Expansion
	// FolderSource lets the body name an ARTIFACT FOLDER instead of a
	// reference: a bucket in the invoking project, and an optional prefix.
	// Off by default, because most toolkits read a credentialed remote and a
	// folder is not one.
	FolderSource bool
	// Refused wraps a refusal the caller can fix; Unavailable one they
	// cannot.
	Refused     error
	Unavailable error

	Minter       Minter
	CallbackBase string
	Lifetime     time.Duration
	// Reasoning, when set, adds the model's catalogue reasoning control to
	// the callback block (SettleReasoning). Nil keeps the block as before.
	Reasoning ModelReasoning
	// NoCallback is for a tool that calls no model and needs no platform
	// callback (#4015: DeepWiki's index reads). No grant is minted, and any
	// llm_settings the caller sent, at either level, is dropped: a block the
	// facade did not write must not reach the provider as if it had.
	NoCallback bool
}

// Rewrite is the Rewriter this configuration describes.
func (rw ReferenceRewriter) Rewrite(
	ctx context.Context, body io.Reader, projectID objectids.ProjectID, userID objectids.UserID,
) ([]byte, Grant, error) {
	envelope, err := Read(body)
	if err != nil {
		return nil, Grant{}, err
	}
	// The route already reads the project as a canonical GUID; this covers a
	// caller that does not come through the route.
	if !projectID.Valid() {
		return nil, Grant{}, fmt.Errorf("%w: project %s is out of range", rw.Refused, projectID)
	}
	if rw.Field != "" {
		named, err := rw.folderInto(envelope)
		if err != nil {
			return nil, Grant{}, err
		}
		if !named {
			if err := rw.expandInto(ctx, envelope, projectID); err != nil {
				return nil, Grant{}, err
			}
		}
	}
	if rw.NoCallback {
		return Unsettled(envelope, projectID)
	}
	return Settle(ctx, envelope, rw.Minter, rw.Reasoning, rw.Provider, rw.CallbackBase, rw.Lifetime, projectID, userID)
}

// Unsettled encodes the body of a call that gets no callback block: no grant
// is minted, and the caller's llm_settings is dropped from the tool's own
// arguments and replaced at the toolkit level by the facade's project-only
// block. A provider host with no identity secret reads the project from
// `organization` (the host's documented fallback; the facade writes it from
// the path it authorised, as CallbackSettings does); with no `api_base` and
// no `api_key` the block reaches no model and no artifact transport.
func Unsettled(envelope *Envelope, projectID objectids.ProjectID) ([]byte, Grant, error) {
	if err := envelope.DropToolParameter("llm_settings"); err != nil {
		return nil, Grant{}, err
	}
	if err := envelope.Set("llm_settings", map[string]any{"organization": projectID.String()}); err != nil {
		return nil, Grant{}, err
	}
	rewritten, err := envelope.Encode()
	if err != nil {
		return nil, Grant{}, err
	}
	return rewritten, Grant{}, nil
}

// folderInto handles a body that names an artifact folder rather than a
// reference, and reports whether it did.
//
// THE SOURCE IS ONE OR THE OTHER. A body naming both is refused rather than
// resolved by precedence: the two name different material, and picking one
// silently is how a caller ends up with a wiki built from something they did
// not choose. The reference field is deleted along the folder path so no
// stale id travels beside the source the facade settled on.
//
// The repository is DERIVED from the validated source, never read from the
// body: a client-supplied `artifact://…` beside a folder block would be a
// second, unvalidated way to name a bucket.
func (rw ReferenceRewriter) folderInto(envelope *Envelope) (bool, error) {
	if !rw.FolderSource {
		return false, nil
	}
	parameters := envelope.Parameters()
	source, named, err := ArtifactSourceIn(parameters, rw.Refused)
	if err != nil || !named {
		return false, err
	}
	if encoded, ok := parameters[rw.Field]; ok && !IsNull(encoded) {
		return false, fmt.Errorf(
			"%w: the request names both a %s and an %s; a wiki has one source",
			rw.Refused, rw.Field, ArtifactSourceField)
	}
	if err := envelope.Set(ArtifactSourceField, source.Block()); err != nil {
		return false, err
	}
	if err := envelope.Set("repository", source.Repository()); err != nil {
		return false, err
	}
	delete(parameters, rw.Field)
	for _, alias := range rw.Aliases {
		delete(parameters, alias)
	}
	return true, nil
}

func (rw ReferenceRewriter) expandInto(ctx context.Context, envelope *Envelope, project objectids.ProjectID) error {
	parameters := envelope.Parameters()
	field, encoded := rw.Field, parameters[rw.Field]
	for _, alias := range rw.Aliases {
		if len(encoded) > 0 && !IsNull(encoded) {
			break
		}
		field, encoded = alias, parameters[alias]
	}
	var (
		reference objectids.ConfigurationID
		owner     map[string]any
		err       error
	)
	if rw.Owner != nil {
		// The client names a toolkit row (a GUID); the reference to expand is
		// the configuration that row stores.
		toolkitID, idErr := RowID(encoded, "configuration.parameters."+field)
		if idErr != nil {
			return idErr
		}
		if reference, owner, err = rw.Owner.reference(ctx, project, toolkitID, rw.Refused, rw.Unavailable); err != nil {
			return err
		}
	} else if reference, err = ConfigurationID(encoded, "configuration.parameters."+field); err != nil {
		return err
	}
	expanded, err := rw.Expand(ctx, project, reference, owner, parameters)
	if err != nil {
		return err
	}
	if err := envelope.Set(rw.Output, expanded); err != nil {
		return err
	}
	for _, alias := range rw.Aliases {
		delete(parameters, alias)
	}
	return nil
}

// reference reads the owning toolkit row and the id it stores.
func (o Owner) reference(
	ctx context.Context, project objectids.ProjectID, toolkitID objectids.ToolkitID, refused, unavailable error,
) (objectids.ConfigurationID, map[string]any, error) {
	if o.Toolkits == nil {
		return objectids.ConfigurationID{}, nil, fmt.Errorf(
			"%w: this deployment cannot expand a toolkit reference", unavailable)
	}
	row, err := o.Toolkits.Get(ctx, project, toolkitID)
	if err != nil {
		if errors.Is(err, repos.ErrCurrentToolkitNotFound) ||
			errors.Is(err, repos.ErrInvalidCurrentToolkitRequest) {
			return objectids.ConfigurationID{}, nil, fmt.Errorf("%w: toolkit %s in project %s", refused, toolkitID, project)
		}
		return objectids.ConfigurationID{}, nil, fmt.Errorf("%w: %s", unavailable, err)
	}
	if !allowed(o.Types, row.Type) {
		return objectids.ConfigurationID{}, nil, fmt.Errorf("%w: toolkit %s is a %q toolkit, which cannot own this reference",
			refused, toolkitID, row.Type)
	}
	settings := ObjectOf(row.Settings)
	for _, key := range o.Keys {
		if id, ok := RowIDOf[objectids.ConfigurationID](settings[key]); ok {
			return id, settings, nil
		}
	}
	return objectids.ConfigurationID{}, nil, fmt.Errorf("%w: toolkit %s stores no %s, so there is nothing to expand",
		refused, toolkitID, strings.Join(o.Keys, " or "))
}

// ErrModelNotAvailable refuses a call whose tool-level llm_model is not in
// the caller's model catalogue for the project (#3970). It is a rejection: the
// caller chose the model and can choose another.
var ErrModelNotAvailable = fmt.Errorf("%w: model not available", ErrRejected)

// Settle mints the callback grant, writes the llm_settings block over
// whatever the client sent, and encodes the body to forward.
//
// The lift is not optional and not a tidy-up (#727): a client's own
// llm_settings in the TOOL parameters would otherwise reach the provider
// beside the facade's block, and that block is what a provider calls back
// with.
//
// The block's model is the one the engine answers with (SettleModel): a
// tool-level llm_model first, else the toolkit configuration's. A model the
// client chose is checked against the project's catalogue BEFORE the mint,
// so a refused model leaves no bearer behind.
func Settle(
	ctx context.Context, envelope *Envelope, minter Minter, reasoning ModelReasoning,
	provider, callbackBase string, lifetime time.Duration, projectID objectids.ProjectID, userID objectids.UserID,
) ([]byte, Grant, error) {
	model, err := SettleModel(ctx, envelope, availabilityFor(reasoning, minter), projectID)
	if err != nil {
		return nil, Grant{}, err
	}
	return settleAs(ctx, envelope, minter, reasoning, provider, callbackBase, lifetime, projectID, userID, model)
}

// settleAs is Settle for a model SettleModel already answered, so a rewrite
// that checks the model early (before it opens a vault) reads the catalogue
// once.
func settleAs(
	ctx context.Context, envelope *Envelope, minter Minter, reasoning ModelReasoning,
	provider, callbackBase string, lifetime time.Duration, projectID objectids.ProjectID, userID objectids.UserID, model string,
) ([]byte, Grant, error) {
	grant, err := minter.Mint(ctx, userID, projectID,
		fmt.Sprintf("%s callback (project %s)", provider, projectID), lifetime)
	if err != nil {
		return nil, Grant{}, err
	}
	block := CallbackSettings(callbackBase, grant, projectID, model)
	if err := envelope.LiftToolLLMSettings(block); err != nil {
		return nil, grant, err
	}
	if err := SettleReasoning(ctx, reasoningFor(reasoning, minter), block, projectID); err != nil {
		return nil, grant, err
	}
	if err := envelope.Set("llm_settings", block); err != nil {
		return nil, grant, err
	}
	rewritten, err := envelope.Encode()
	if err != nil {
		return nil, grant, err
	}
	return rewritten, grant, nil
}

// SettleModel is the model a call answers with, as the engines read it out
// of the merged parameters. The host overlays every truthy tool argument on
// the configuration, and the engines take the first non-empty of
// `llm_model`, then `toolkit_configuration_llm_model`. So the caller can
// choose a model through either key: its `llm_model` always wins, and its
// `toolkit_configuration_llm_model` wins when the configuration names no
// `llm_model`.
//
// A model the configuration did not name is the caller's choice, and is
// admitted only when the project's catalogue has it; an absent catalogue
// reader or an unreadable catalogue is ErrSourceUnavailable, never an
// admission. With no choice, the configured `llm_model` is the answer, as
// before.
func SettleModel(ctx context.Context, envelope *Envelope, catalogue ModelAvailability, projectID objectids.ProjectID) (string, error) {
	config := envelope.Parameters()
	configured := String(config, "llm_model")
	tool, err := envelope.ToolParameters()
	if err != nil {
		return "", err
	}
	merged := make(map[string]json.RawMessage, len(config))
	maps.Copy(merged, config)
	for _, key := range engineModelKeys {
		if String(tool, key) != "" {
			merged[key] = tool[key]
		}
	}
	chosen := FirstString(merged, engineModelKeys...)
	if chosen == "" || chosen == FirstString(config, engineModelKeys...) {
		return configured, nil
	}
	if catalogue == nil {
		return "", fmt.Errorf("%w: %w", ErrSourceUnavailable, errNoCatalogue)
	}
	available, err := catalogue.ModelAvailable(ctx, projectID, chosen)
	if err != nil {
		return "", fmt.Errorf("%w: the model catalogue could not be read: %w", ErrSourceUnavailable, err)
	}
	if !available {
		return "", fmt.Errorf("%w: %q is not in project %s's model catalogue", ErrModelNotAvailable, chosen, projectID)
	}
	return chosen, nil
}

// engineModelKeys are the parameters the Inventory engine reads its model
// from, in its order of preference (`model_name`), ahead of the llm_settings
// block. DeepWiki reads only that block, which Settle writes from the same
// answer, so both engines answer with the model checked here.
var engineModelKeys = []string{"llm_model", "toolkit_configuration_llm_model"}

// FirstText reads the first of several settings keys carrying a non-empty
// string.
func FirstText(settings map[string]any, keys ...string) string {
	for _, key := range keys {
		if value := Text(settings[key]); value != "" {
			return value
		}
	}
	return ""
}

// CallbackOnly is the rewrite of a tool that names no reference but calls
// the platform back: the callback block (a minted bearer, the gateway, the
// model) and nothing else — DeepWiki's `wiki_query`, Inventory's
// `investigate`. A refusal is ErrRejected, an outage ErrSourceUnavailable.
func CallbackOnly(provider string, minter Minter, reasoning ModelReasoning, callbackBase string, lifetime time.Duration) Rewriter {
	return ReferenceRewriter{
		Reasoning:    reasoning,
		Provider:     provider,
		Refused:      ErrRejected,
		Unavailable:  ErrSourceUnavailable,
		Minter:       minter,
		CallbackBase: callbackBase,
		Lifetime:     lifetime,
	}.Rewrite
}

// ForTools is a RewriteFor that chooses rewrite for the named tools, of any
// toolkit, and the Invocation's own Rewrite for every other tool.
func ForTools(rewrite Rewriter, tools ...string) func(toolkitName, toolName string) Rewriter {
	return func(_, toolName string) Rewriter {
		if slices.Contains(tools, toolName) {
			return rewrite
		}
		return nil
	}
}
