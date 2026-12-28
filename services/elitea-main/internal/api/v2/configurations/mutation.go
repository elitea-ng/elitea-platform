package configurations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
)

const (
	MaxCurrentConfigurationMutationBodyBytes = int64(1 << 20)
	maxCurrentConfigurationMutationJSONDepth = 128

	CurrentConfigurationMutationMode     = auth.PermissionModeDefault
	CurrentConfigurationCreatePermission = "configurations.configuration.create"
	CurrentConfigurationUpdatePermission = "configurations.configuration.update"
	CurrentConfigurationDeletePermission = "configurations.configuration.delete"
)

var ErrInvalidCurrentConfigurationMutationRoute = errors.New("invalid current configuration mutation route dependencies")

// CurrentConfigurationMutator is the application boundary required by the
// current Configurations mutation endpoints. The application commands contain
// only caller-owned fields plus server-derived project and author identities.
type CurrentConfigurationMutator interface {
	Create(context.Context, configurationapp.CurrentConfigurationCreateRequest) (configurationapp.CurrentConfiguration, error)
	Update(context.Context, configurationapp.CurrentConfigurationUpdateRequest) (configurationapp.CurrentConfiguration, error)
	Delete(context.Context, configurationapp.CurrentConfigurationDeleteRequest) error
}

var _ CurrentConfigurationMutator = (*configurationapp.CurrentConfigurationMutationService)(nil)

// CurrentConfigurationMutationRoute owns the exact current POST, PUT, and
// DELETE paths. Construction binds authentication and project-scoped RBAC;
// production composition may mount the route only with the complete mutation
// service (registry validation, secret lifecycle, events, and persistence).
type CurrentConfigurationMutationRoute struct {
	handler  http.Handler
	mutation *currentConfigurationMutationHandler
}

// reader reads the stored type of the row an update or a delete reaches: the
// route gate's central branch and the guarded-type rule decide on it, as they
// do on the compatibility routes this route shadows (#3024). tracing is the
// compatibility routes' tracing rule, on the body type of a create and the
// stored type of an update or a delete (#3032).
func NewCurrentConfigurationMutationRoute(
	mutator CurrentConfigurationMutator,
	reader CurrentConfigurationReader,
	authConfig apimw.AuthConfig,
	permissions auth.PermissionResolver,
	tracing TracingRule,
) (*CurrentConfigurationMutationRoute, error) {
	if mutator == nil || reader == nil || !authConfig.CredentialPlaneComposed() || permissions == nil ||
		!tracing.composed() {
		return nil, ErrInvalidCurrentConfigurationMutationRoute
	}

	override := currentSettingsOverride(reader, permissions)
	handler := &currentConfigurationMutationHandler{
		mutator: mutator, permissions: permissions, storedType: currentStoredType(reader), tracing: tracing,
		reader: reader,
	}
	post := currentConfigurationMutationEndpoint(
		handler.create,
		CurrentConfigurationListPath,
		CurrentConfigurationCreatePermission,
		authConfig,
		permissions,
		override,
	)
	put := currentConfigurationMutationEndpoint(
		handler.update,
		CurrentConfigurationDetailsPath,
		CurrentConfigurationUpdatePermission,
		authConfig,
		permissions,
		override,
	)
	deleteEndpoint := currentConfigurationMutationEndpoint(
		handler.delete,
		CurrentConfigurationDetailsPath,
		CurrentConfigurationDeletePermission,
		authConfig,
		permissions,
		override,
	)

	router := chi.NewRouter()
	router.Method(http.MethodPost, CurrentConfigurationListPath, post)
	router.Method(http.MethodPut, CurrentConfigurationDetailsPath, put)
	router.Method(http.MethodDelete, CurrentConfigurationDetailsPath, deleteEndpoint)
	return &CurrentConfigurationMutationRoute{handler: router, mutation: handler}, nil
}

func currentConfigurationMutationEndpoint(
	handler http.HandlerFunc,
	pattern string,
	permission string,
	authConfig apimw.AuthConfig,
	permissions auth.PermissionResolver,
	override settingsOverrideGate,
) http.Handler {
	endpoint := http.Handler(handler)
	endpoint = currentConfigurationGate(permissions, override, pattern, permission)(endpoint)
	return apimw.Auth(authConfig)(endpoint)
}

// settingsWriteForbidden is the guarded-type rule of the compatibility routes
// (projectSettingsWriteForbidden): a guarded project setting is written by a
// member who holds models.project_settings.edit, or through the central
// branch, and a request the central branch admitted writes nothing else.
func (h *currentConfigurationMutationHandler) settingsWriteForbidden(
	w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID, typeNames ...string,
) bool {
	// The tracing rule before the guarded-type rule, as on the compatibility
	// routes, so a caller who fails both rules gets the same 403 body from
	// either route (#3032). Body validation runs before both on each route,
	// with each route's own validator, so a malformed body may answer 400
	// differently.
	if h.tracing.forbidden(r.Context(), projectID, typeNames...) {
		writeCurrentConfigurationMutationError(w, http.StatusForbidden, tracingConfigurationsForbiddenMessage, "type")
		return true
	}
	if !projectSettingsWriteForbidden(r.Context(), h.permissions, projectID.String(), typeNames...) {
		return false
	}
	writeCurrentConfigurationMutationError(w, http.StatusForbidden, settingsForbiddenMessage(typeNames...), "type")
	return true
}

// storedRowType is the stored type of the row an update or a delete reaches,
// for the guarded-type rule. A row that is not there is left to the mutator,
// which answers 404; a failed read answers 500 here, and is logged. The read
// fails closed for every type: the type is what it reads, so it cannot first
// tell a guarded row from another. It runs again after a central admission,
// on purpose: the rule decides on the type the write is about to change, not
// on what the gate read before it.
func (h *currentConfigurationMutationHandler) storedRowType(w http.ResponseWriter, r *http.Request) (string, bool) {
	stored, err := h.storedType(r)
	if err != nil {
		slog.ErrorContext(r.Context(), "configuration mutation: read the stored type", "err", err)
		writeCurrentConfigurationMutationError(w, http.StatusInternalServerError, "Unexpected error", "unknown")
		return "", false
	}
	return stored, true
}

func (route *CurrentConfigurationMutationRoute) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if route == nil || route.handler == nil {
		http.NotFound(w, r)
		return
	}
	route.handler.ServeHTTP(w, r)
}

type currentConfigurationMutationHandler struct {
	mutator     CurrentConfigurationMutator
	permissions auth.PermissionResolver
	storedType  func(*http.Request) (string, error)
	tracing     TracingRule
	// reader reads the row a delete is about to remove, for the credential
	// change announcement. credentialChanges is nil until
	// WithCredentialChanges sets it, and announces nothing then.
	reader            CurrentConfigurationReader
	credentialChanges credentialchange.Notifier
}

// WithCredentialChanges announces every committed update or delete of an
// ai_credentials row through this route on n (issue #3515), as the
// compatibility routes do. It returns the route.
func (route *CurrentConfigurationMutationRoute) WithCredentialChanges(n credentialchange.Notifier) *CurrentConfigurationMutationRoute {
	if route != nil && route.mutation != nil {
		route.mutation.credentialChanges = n
	}
	return route
}

func (h *currentConfigurationMutationHandler) create(w http.ResponseWriter, r *http.Request) {
	projectID, ok := currentProjectID(chi.URLParam(r, "projectID"))
	if !ok {
		writeCurrentConfigurationMutationError(w, http.StatusNotFound, "project not found", "project_id")
		return
	}
	authorID, ok := currentConfigurationMutationAuthorID(r.Context())
	if !ok {
		writeCurrentConfigurationMutationError(w, http.StatusUnauthorized, "authentication required", "author_id")
		return
	}

	fields, requestError := decodeCurrentConfigurationMutationObject(w, r, currentConfigurationCreateField)
	if requestError != nil {
		writeCurrentConfigurationMutationError(w, requestError.status, requestError.message, requestError.field)
		return
	}
	eliteaTitle, requestError := requiredCurrentConfigurationString(fields, "elitea_title")
	if requestError != nil {
		writeCurrentConfigurationMutationError(w, requestError.status, requestError.message, requestError.field)
		return
	}
	var label *string
	if raw, present := fields["label"]; present {
		if err := decodeCurrentConfigurationMutationScalar(raw, &label, true); err != nil {
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid field value", "label")
			return
		}
	}
	configurationType, requestError := requiredCurrentConfigurationString(fields, "type")
	if requestError != nil {
		writeCurrentConfigurationMutationError(w, requestError.status, requestError.message, requestError.field)
		return
	}
	if h.settingsWriteForbidden(w, r, projectID, configurationType) {
		return
	}
	data, requestError := requiredCurrentConfigurationObject(fields, "data")
	if requestError != nil {
		writeCurrentConfigurationMutationError(w, requestError.status, requestError.message, requestError.field)
		return
	}
	shared := false
	if raw, present := fields["shared"]; present {
		if err := decodeCurrentConfigurationMutationScalar(raw, &shared, false); err != nil {
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid field value", "shared")
			return
		}
	}

	configuration, err := h.mutator.Create(r.Context(), configurationapp.CurrentConfigurationCreateRequest{
		ProjectID:   projectID,
		AuthorID:    authorID,
		EliteaTitle: eliteaTitle,
		Label:       label,
		Type:        configurationType,
		Shared:      shared,
		Data:        data,
	})
	if err != nil {
		writeCurrentConfigurationMutationServiceError(w, err)
		return
	}
	writeCurrentConfigurationMutationDTO(w, configuration)
}

func (h *currentConfigurationMutationHandler) update(w http.ResponseWriter, r *http.Request) {
	projectID, configurationID, ok := currentConfigurationMutationIDs(r)
	if !ok {
		writeCurrentConfigurationMutationTargetError(w, projectID)
		return
	}
	authorID, ok := currentConfigurationMutationAuthorID(r.Context())
	if !ok {
		writeCurrentConfigurationMutationError(w, http.StatusUnauthorized, "authentication required", "author_id")
		return
	}

	fields, requestError := decodeCurrentConfigurationMutationObject(w, r, currentConfigurationUpdateField)
	if requestError != nil {
		writeCurrentConfigurationMutationError(w, requestError.status, requestError.message, requestError.field)
		return
	}
	// An update keeps the stored type (the body has no `type` field), so the
	// stored type is the type it writes.
	stored, ok := h.storedRowType(w, r)
	if !ok || h.settingsWriteForbidden(w, r, projectID, stored) {
		return
	}
	request := configurationapp.CurrentConfigurationUpdateRequest{
		ProjectID:       projectID,
		ConfigurationID: configurationID,
		AuthorID:        authorID,
	}
	if raw, present := fields["elitea_title"]; present {
		var value string
		if err := decodeCurrentConfigurationMutationScalar(raw, &value, false); err != nil {
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid field value", "elitea_title")
			return
		}
		request.EliteaTitle = &value
	}
	if raw, present := fields["label"]; present {
		request.LabelSet = true
		if err := decodeCurrentConfigurationMutationScalar(raw, &request.Label, true); err != nil {
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid field value", "label")
			return
		}
	}
	if raw, present := fields["data"]; present {
		request.DataSet = true
		value, err := decodeCurrentConfigurationMutationObjectField(raw, true)
		if err != nil {
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid field value", "data")
			return
		}
		request.Data = value
	}
	if raw, present := fields["meta"]; present {
		request.MetaSet = true
		value, err := decodeCurrentConfigurationMutationObjectField(raw, true)
		if err != nil {
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid field value", "meta")
			return
		}
		request.Meta = value
	}
	if raw, present := fields["shared"]; present {
		var value bool
		if err := decodeCurrentConfigurationMutationScalar(raw, &value, false); err != nil {
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid field value", "shared")
			return
		}
		request.Shared = &value
	}

	configuration, err := h.mutator.Update(r.Context(), request)
	if err != nil {
		writeCurrentConfigurationMutationServiceError(w, err)
		return
	}
	announceCredentialRow(r.Context(), h.credentialChanges, configuration.ProjectID,
		configuration.Section, configuration.ID)
	writeCurrentConfigurationMutationDTO(w, configuration)
}

func (h *currentConfigurationMutationHandler) delete(w http.ResponseWriter, r *http.Request) {
	projectID, configurationID, ok := currentConfigurationMutationIDs(r)
	if !ok {
		writeCurrentConfigurationMutationTargetError(w, projectID)
		return
	}
	authorID, ok := currentConfigurationMutationAuthorID(r.Context())
	if !ok {
		writeCurrentConfigurationMutationError(w, http.StatusUnauthorized, "authentication required", "author_id")
		return
	}
	stored, ok := h.storedRowType(w, r)
	if !ok || h.settingsWriteForbidden(w, r, projectID, stored) {
		return
	}
	deleted := h.credentialRowBeforeDelete(r, projectID, configurationID)
	if err := h.mutator.Delete(r.Context(), configurationapp.CurrentConfigurationDeleteRequest{
		ProjectID:       projectID,
		ConfigurationID: configurationID,
		AuthorID:        authorID,
	}); err != nil {
		writeCurrentConfigurationMutationServiceError(w, err)
		return
	}
	if deleted != nil {
		announceCredentialRow(r.Context(), h.credentialChanges, deleted.ProjectID,
			deleted.Section, deleted.ID)
	}
	setCurrentConfigurationMutationResponseHeaders(w)
	w.WriteHeader(http.StatusNoContent)
}

// writeCurrentConfigurationMutationTargetError answers a path that names no
// row. A configuration id that is not a GUID gets the answer of an unknown
// configuration; a bad project id is a bad request.
func writeCurrentConfigurationMutationTargetError(w http.ResponseWriter, projectID objectids.ProjectID) {
	if projectID.Valid() {
		writeCurrentConfigurationMutationServiceError(w, configurationapp.ErrCurrentConfigurationNotFound)
		return
	}
	writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "invalid configuration", "project_id")
}

func currentConfigurationMutationIDs(r *http.Request) (objectids.ProjectID, objectids.ConfigurationID, bool) {
	projectID, projectOK := currentProjectID(chi.URLParam(r, "projectID"))
	configurationID, configurationOK := currentConfigurationID(chi.URLParam(r, "configID"))
	return projectID, configurationID, projectOK && configurationOK
}

func currentConfigurationMutationAuthorID(ctx context.Context) (objectids.UserID, bool) {
	principal, ok := auth.UserFromContext(ctx)
	if !ok {
		return objectids.UserID{}, false
	}
	authorID, ok := principal.OwningUserID()
	if !ok {
		return objectids.UserID{}, false
	}
	return authorID, true
}

func currentConfigurationCreateField(field string) bool {
	switch field {
	case "elitea_title", "label", "type", "shared", "data":
		return true
	default:
		return false
	}
}

func currentConfigurationUpdateField(field string) bool {
	switch field {
	case "elitea_title", "label", "data", "meta", "shared":
		return true
	default:
		return false
	}
}

type currentConfigurationMutationRequestError struct {
	status  int
	message string
	field   string
}

func decodeCurrentConfigurationMutationObject(
	w http.ResponseWriter,
	r *http.Request,
	allowed func(string) bool,
) (map[string]json.RawMessage, *currentConfigurationMutationRequestError) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
		return nil, currentConfigurationMutationBadRequest("invalid request body", "body")
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxCurrentConfigurationMutationBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			return nil, &currentConfigurationMutationRequestError{
				status: http.StatusRequestEntityTooLarge, message: "request body too large", field: "body",
			}
		}
		return nil, currentConfigurationMutationBadRequest("invalid request body", "body")
	}
	if err := validateCurrentConfigurationMutationJSON(raw); err != nil {
		return nil, currentConfigurationMutationBadRequest("invalid request body", "body")
	}

	fields := make(map[string]json.RawMessage)
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, currentConfigurationMutationBadRequest("invalid request body", "body")
	}
	unknown := make([]string, 0)
	for field := range fields {
		if !allowed(field) {
			unknown = append(unknown, field)
		}
	}
	if len(unknown) != 0 {
		sort.Strings(unknown)
		return nil, currentConfigurationMutationBadRequest("field is not allowed", safeCurrentConfigurationMutationField(unknown[0]))
	}
	return fields, nil
}

func requiredCurrentConfigurationString(
	fields map[string]json.RawMessage,
	field string,
) (string, *currentConfigurationMutationRequestError) {
	raw, present := fields[field]
	if !present {
		return "", currentConfigurationMutationBadRequest("field is required", field)
	}
	var value string
	if err := decodeCurrentConfigurationMutationScalar(raw, &value, false); err != nil {
		return "", currentConfigurationMutationBadRequest("invalid field value", field)
	}
	return value, nil
}

func requiredCurrentConfigurationObject(
	fields map[string]json.RawMessage,
	field string,
) (map[string]any, *currentConfigurationMutationRequestError) {
	raw, present := fields[field]
	if !present {
		return nil, currentConfigurationMutationBadRequest("field is required", field)
	}
	value, err := decodeCurrentConfigurationMutationObjectField(raw, false)
	if err != nil {
		return nil, currentConfigurationMutationBadRequest("invalid field value", field)
	}
	return value, nil
}

func decodeCurrentConfigurationMutationScalar(raw json.RawMessage, target any, nullable bool) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && !nullable {
		return errors.New("null is not allowed")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("field contains trailing JSON")
	}
	return nil
}

func decodeCurrentConfigurationMutationObjectField(raw json.RawMessage, nullable bool) (map[string]any, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if nullable {
			return nil, nil
		}
		return nil, errors.New("null is not allowed")
	}
	var value map[string]any
	if err := decodeCurrentConfigurationMutationScalar(raw, &value, false); err != nil || value == nil {
		return nil, errors.New("field must be an object")
	}
	return value, nil
}

func validateCurrentConfigurationMutationJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("request body must be an object")
	}
	if err := consumeCurrentConfigurationMutationJSONObject(decoder, 1); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body contains trailing JSON")
		}
		return err
	}
	return nil
}

func consumeCurrentConfigurationMutationJSONObject(decoder *json.Decoder, depth int) error {
	if depth > maxCurrentConfigurationMutationJSONDepth {
		return errors.New("request body nesting is too deep")
	}
	seen := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		field, ok := token.(string)
		if !ok {
			return errors.New("object field is not a string")
		}
		if _, duplicate := seen[field]; duplicate {
			return errors.New("duplicate object field")
		}
		seen[field] = struct{}{}
		if err := consumeCurrentConfigurationMutationJSONValue(decoder, depth); err != nil {
			return err
		}
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return errors.New("object is not closed")
	}
	return nil
}

func consumeCurrentConfigurationMutationJSONValue(decoder *json.Decoder, depth int) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		return consumeCurrentConfigurationMutationJSONObject(decoder, depth+1)
	case '[':
		if depth >= maxCurrentConfigurationMutationJSONDepth {
			return errors.New("request body nesting is too deep")
		}
		for decoder.More() {
			if err := consumeCurrentConfigurationMutationJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return errors.New("array is not closed")
		}
		return nil
	default:
		return errors.New("unexpected JSON delimiter")
	}
}

func currentConfigurationMutationBadRequest(message, field string) *currentConfigurationMutationRequestError {
	return &currentConfigurationMutationRequestError{status: http.StatusBadRequest, message: message, field: field}
}

func safeCurrentConfigurationMutationField(field string) string {
	if field == "" || len(field) > 128 {
		return "body"
	}
	for _, character := range field {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || character == '_' || character == '-' || character == '.' {
			continue
		}
		return "body"
	}
	return field
}

func writeCurrentConfigurationMutationDTO(w http.ResponseWriter, configuration configurationapp.CurrentConfiguration) {
	setCurrentConfigurationMutationResponseHeaders(w)
	writeJSON(w, http.StatusOK, newCurrentConfigurationDTO(configuration))
}

func setCurrentConfigurationMutationResponseHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func writeCurrentConfigurationMutationServiceError(w http.ResponseWriter, err error) {
	var mutationError *configurationapp.CurrentConfigurationMutationError
	if errors.As(err, &mutationError) {
		field := mutationError.Field
		if field == "" {
			field = "unknown"
		}
		switch mutationError.Code {
		case configurationapp.CurrentConfigurationMutationInvalid:
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "Invalid configuration", field)
		case configurationapp.CurrentConfigurationMutationUnknownType:
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "Unknown configuration type", field)
		case configurationapp.CurrentConfigurationMutationRetiredType:
			writeCurrentConfigurationMutationError(
				w, http.StatusBadRequest, configurationapp.RetiredPgvectorConfigurationMessage, field)
		case configurationapp.CurrentConfigurationMutationNormalizationRequired:
			writeCurrentConfigurationMutationError(
				w,
				http.StatusNotImplemented,
				"Configuration normalization is not implemented for this type",
				field,
			)
		case configurationapp.CurrentConfigurationMutationImmutable:
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "Configuration field is immutable", field)
		case configurationapp.CurrentConfigurationMutationPlatformOnly:
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest, keylessCredentialPlatformOnlyMessage, field)
		case configurationapp.CurrentConfigurationMutationReentryRequired:
			setCurrentConfigurationMutationResponseHeaders(w)
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": savedvalue.AddressChanged, "field": safeCurrentConfigurationMutationField(field),
				"code": savedvalue.ReentryCode,
			})
		case configurationapp.CurrentConfigurationMutationSharedNotAllowed:
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest,
				"shared_config_not_allowed: this configuration type can only be used by its own project", field)
		case configurationapp.CurrentConfigurationMutationEngineNotAdmitted:
			writeCurrentConfigurationMutationError(w, http.StatusBadRequest,
				configurationapp.BrowserEngineNotAdmittedMessage, field)
		default:
			writeCurrentConfigurationMutationError(w, http.StatusInternalServerError, "Unexpected error", "unknown")
		}
		return
	}
	switch {
	case errors.Is(err, configurationapp.ErrCurrentConfigurationNotFound):
		writeCurrentConfigurationMutationError(w, http.StatusNotFound, "Configuration not found", "configuration_id")
	case errors.Is(err, configurationapp.ErrCurrentConfigurationConflict):
		writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "Configuration already exists", "elitea_title")
	case errors.Is(err, configurationapp.ErrInvalidCurrentConfigurationRequest),
		errors.Is(err, configurationapp.ErrInvalidCurrentConfigurationMutation):
		writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "Invalid configuration", "unknown")
	case errors.Is(err, configurationapp.ErrUnknownCurrentConfigurationType):
		writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "Unknown configuration type", "type")
	case errors.Is(err, configurationapp.ErrCurrentConfigurationNormalizationRequired):
		writeCurrentConfigurationMutationError(
			w,
			http.StatusNotImplemented,
			"Configuration normalization is not implemented for this type",
			"data",
		)
	case errors.Is(err, configurationapp.ErrImmutableCurrentConfigurationField):
		writeCurrentConfigurationMutationError(w, http.StatusBadRequest, "Configuration field is immutable", "unknown")
	default:
		writeCurrentConfigurationMutationError(w, http.StatusInternalServerError, "Unexpected error", "unknown")
	}
}

func writeCurrentConfigurationMutationError(w http.ResponseWriter, status int, message, field string) {
	setCurrentConfigurationMutationResponseHeaders(w)
	writeJSON(w, status, struct {
		Error string `json:"error"`
		Field string `json:"field"`
	}{
		Error: message,
		Field: safeCurrentConfigurationMutationField(field),
	})
}

// credentialRowBeforeDelete reads the row a delete is about to remove, when
// a credential change is announced at all. A failed read announces nothing:
// the gateway cache TTL then applies, and the delete itself is not affected.
func (h *currentConfigurationMutationHandler) credentialRowBeforeDelete(
	r *http.Request, projectID objectids.ProjectID, configurationID objectids.ConfigurationID,
) *configurationapp.CurrentConfiguration {
	if h.credentialChanges == nil || h.reader == nil {
		return nil
	}
	row, err := h.reader.Get(r.Context(), projectID, configurationID)
	if err != nil || (row.Section != credentialSection && !isModelSection(row.Section)) {
		return nil
	}
	return &row
}
