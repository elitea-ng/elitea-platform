package storage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"reflect"
	"strconv"
	"sync/atomic"

	"gopkg.in/yaml.v3"
)

// Code declaration inspection does not evaluate graph state or run a graph.
func SavedCodePolicies(instructions string) (map[string][]byte, error) {
	nodes, err := savedCodeNodes(instructions)
	if err != nil {
		return nil, err
	}
	policies := map[string][]byte{}
	total := 0
	for _, node := range nodes.Content {
		fields, err := savedCodeShallowFields(node)
		if err != nil {
			return nil, err
		}
		kind, _ := savedCodeScalar(fields["type"])
		if kind != "code" {
			continue
		}
		id, raw, err := decodeSavedCodePolicy(node)
		if err != nil {
			return nil, err
		}
		if _, present := policies[id]; present {
			return nil, ErrContentRejected
		}
		total += len(raw)
		if total > 16*1024*1024 {
			return nil, ErrContentRejected
		}
		policies[id] = raw
	}
	return policies, nil
}

// Parse one bounded document through the same declaration normalization owner.
// savedCodeParses counts savedCodeRoot's YAML parses (R8 measurement).
var savedCodeParses atomic.Int64

// SavedCodeParsesForTests is the number of saved-code YAML parses so far.
func SavedCodeParsesForTests() int64 { return savedCodeParses.Load() }

func savedCodeRoot(instructions string) (*yaml.Node, error) {
	if len(instructions) == 0 || len(instructions) > 1024*1024 {
		return nil, ErrContentRejected
	}
	savedCodeParses.Add(1)
	var document yaml.Node
	decoder := yaml.NewDecoder(bytes.NewBufferString(instructions))
	if decoder.Decode(&document) != nil || len(document.Content) != 1 {
		return nil, ErrContentRejected
	}
	var trailing yaml.Node
	if decoder.Decode(&trailing) != io.EOF {
		return nil, ErrContentRejected
	}
	root, err := savedCodeResolvedNode(document.Content[0])
	if err != nil || root.Kind != yaml.MappingNode {
		return nil, ErrContentRejected
	}
	if validateDebugYAML(root, 0, new(int)) != nil {
		return nil, ErrContentRejected
	}
	return root, nil
}
func savedCodeNodes(instructions string) (*yaml.Node, error) {
	return ParseSavedCodeDocument(instructions).Nodes()
}

func savedCodeNodesOf(root *yaml.Node) (*yaml.Node, error) {
	fields, err := savedCodeShallowFields(root)
	if err != nil {
		return nil, ErrContentRejected
	}
	nodes, err := savedCodeResolvedNode(fields["nodes"])
	if err != nil || nodes.Kind != yaml.SequenceNode || len(nodes.Content) > 128 {
		return nil, ErrContentRejected
	}
	return nodes, nil
}

// Document validation traverses aliases by identity without materializing them.
// Selected declaration validation expands each occurrence with a strict budget.
type savedCodeYAMLBudget struct{ nodes, bytes int }

func validateDebugYAML(n *yaml.Node, depth int, count *int) error {
	budget := savedCodeYAMLBudget{}
	err := walkSavedCodeYAML(n, depth, &budget, map[*yaml.Node]bool{}, map[*yaml.Node]bool{}, false)
	*count = budget.nodes
	return err
}
func walkSavedCodeYAML(n *yaml.Node, depth int, budget *savedCodeYAMLBudget, active, seen map[*yaml.Node]bool, expand bool) error {
	if n == nil || depth > 64 || active[n] {
		return ErrContentRejected
	}
	if !expand && seen[n] {
		return nil
	}
	budget.nodes++
	budget.bytes += len(n.Value)
	if budget.nodes > 65536 || budget.bytes > 2*1024*1024 {
		return ErrContentRejected
	}
	active[n] = true
	defer delete(active, n)
	if n.Kind == yaml.AliasNode {
		if walkSavedCodeYAML(n.Alias, depth+1, budget, active, seen, expand) != nil {
			return ErrContentRejected
		}
	} else {
		if n.Kind == yaml.MappingNode {
			if len(n.Content)%2 != 0 {
				return ErrContentRejected
			}
			keys := map[string]bool{}
			for i := 0; i < len(n.Content); i += 2 {
				key, err := savedCodeResolvedNode(n.Content[i])
				if err != nil || key.Kind != yaml.ScalarNode || keys[key.Value] {
					return ErrContentRejected
				}
				keys[key.Value] = true
			}
		}
		for _, child := range n.Content {
			if walkSavedCodeYAML(child, depth+1, budget, active, seen, expand) != nil {
				return ErrContentRejected
			}
		}
	}
	seen[n] = true
	return nil
}
func savedCodeResolvedNode(n *yaml.Node) (*yaml.Node, error) {
	seen := map[*yaml.Node]bool{}
	for depth := 0; n != nil && depth <= 64; depth++ {
		if seen[n] {
			return nil, ErrContentRejected
		}
		seen[n] = true
		if n.Kind != yaml.AliasNode {
			return n, nil
		}
		n = n.Alias
	}
	return nil, ErrContentRejected
}
func savedCodeShallowFields(n *yaml.Node) (map[string]*yaml.Node, error) {
	n, err := savedCodeResolvedNode(n)
	if err != nil || n.Kind != yaml.MappingNode || len(n.Content)%2 != 0 {
		return nil, ErrContentRejected
	}
	fields := map[string]*yaml.Node{}
	for i := 0; i < len(n.Content); i += 2 {
		key, err := savedCodeScalar(n.Content[i])
		if err != nil {
			return nil, ErrContentRejected
		}
		if _, ok := fields[key]; ok {
			return nil, ErrContentRejected
		}
		fields[key] = n.Content[i+1]
	}
	return fields, nil
}
func savedCodeScalar(n *yaml.Node) (string, error) {
	n, err := savedCodeResolvedNode(n)
	if err != nil || n.Kind != yaml.ScalarNode {
		return "", ErrContentRejected
	}
	var value any
	if n.Decode(&value) != nil {
		return "", ErrContentRejected
	}
	text, ok := value.(string)
	if !ok {
		return "", ErrContentRejected
	}
	return text, nil
}
func decodeSavedCodePolicy(node *yaml.Node) (string, []byte, error) {
	if walkSavedCodeYAML(node, 0, &savedCodeYAMLBudget{}, map[*yaml.Node]bool{}, map[*yaml.Node]bool{}, true) != nil {
		return "", nil, ErrContentRejected
	}
	value, err := decodeSavedCodeYAMLValue(node, 0, &savedCodeYAMLBudget{}, map[*yaml.Node]bool{})
	fields, ok := value.(map[string]any)
	if err != nil || !ok || fields["type"] != "code" {
		return "", nil, ErrContentRejected
	}
	id, ok := fields["id"].(string)
	if ok {
		id = normalizeCodeDebugID(id)
		fields["id"] = id
	}
	if !ok || !codeDebugNodeID(id) {
		return "", nil, ErrContentRejected
	}
	if transition, ok := fields["transition"].(string); ok {
		fields["transition"] = normalizeCodeDebugID(transition)
	}
	if err := normalizeSavedCodeSettingsYAML(node, fields); err != nil {
		return "", nil, err
	}
	if source, ok := fields["code"].(string); ok {
		fields["code"] = map[string]any{"type": "fixed", "value": source}
	}
	for key, def := range map[string]any{"language": "python", "input": []any{}, "output": []any{}, "structured_output": false, "debug": false, "transition": nil} {
		if _, ok := fields[key]; !ok {
			fields[key] = def
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return "", nil, ErrContentRejected
	}
	if len(raw) > 2*1024*1024 {
		return "", nil, ErrContentRejected
	}
	return id, raw, nil
}

// Resolve aliases without yaml.v3's implicit merge-key application. The owning
// Rust compiler first reads Value and does not apply_merge, so << remains a
// literal saved field and must participate in exact configuration comparison.
func decodeSavedCodeYAMLValue(n *yaml.Node, depth int, budget *savedCodeYAMLBudget, active map[*yaml.Node]bool) (any, error) {
	if n == nil || depth > 64 || active[n] {
		return nil, ErrContentRejected
	}
	budget.nodes++
	budget.bytes += len(n.Value)
	if budget.nodes > 65536 || budget.bytes > 2*1024*1024 {
		return nil, ErrContentRejected
	}
	active[n] = true
	defer delete(active, n)
	switch n.Kind {
	case yaml.AliasNode:
		return decodeSavedCodeYAMLValue(n.Alias, depth+1, budget, active)
	case yaml.ScalarNode:
		var value any
		if n.Decode(&value) != nil {
			return nil, ErrContentRejected
		}
		return value, nil
	case yaml.SequenceNode:
		values := make([]any, 0, len(n.Content))
		for _, child := range n.Content {
			value, err := decodeSavedCodeYAMLValue(child, depth+1, budget, active)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		return values, nil
	case yaml.MappingNode:
		if len(n.Content)%2 != 0 {
			return nil, ErrContentRejected
		}
		fields := make(map[string]any, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			key, err := decodeSavedCodeYAMLValue(n.Content[i], depth+1, budget, active)
			name, ok := key.(string)
			if err != nil || !ok {
				return nil, ErrContentRejected
			}
			if _, present := fields[name]; present {
				return nil, ErrContentRejected
			}
			value, err := decodeSavedCodeYAMLValue(n.Content[i+1], depth+1, budget, active)
			if err != nil {
				return nil, err
			}
			fields[name] = value
		}
		return fields, nil
	default:
		return nil, ErrContentRejected
	}
}

func normalizeCodeDebugID(value string) string {
	if codeDebugNodeID(value) || value == "" || len(value) > 128 {
		return value
	}
	var result []byte
	for _, b := range []byte(value) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.' {
			if b == '.' {
				b = '_'
			}
			result = append(result, b)
		}
	}
	if len(result) == 0 || len(result) > 128 {
		return value
	}
	return string(result)
}

// This DTO contains a saved user declaration. It contains no resolved runtime grants.
type SavedCodeDeclaration struct {
	ConfigurationDigest    [32]byte
	Language               string
	Source                 json.RawMessage
	Input                  []string
	Output                 []string
	StructuredOutput       bool
	Debug                  bool
	PlatformClient         bool
	Workspace              json.RawMessage
	Recovery               json.RawMessage
	FailureHandler         json.RawMessage
	Settings               json.RawMessage
	SettingsRetryOnFail    bool
	SettingsMaxTries       uint16
	SettingsTimeoutSeconds uint32
}

// Compare semantic saved fields before hashing the exact Rust serde configuration bytes.
// Do not hash a Go reserialization: key order and string escaping differ.
func MatchOriginalSavedCodeConfiguration(policy []byte, configurationJSON string) (SavedCodeDeclaration, error) {
	empty := SavedCodeDeclaration{}
	if len(policy) > 2*1024*1024 || len(configurationJSON) > 2*1024*1024 {
		return empty, ErrContentRejected
	}
	original, err := codeDebugJSONObject(policy)
	if err != nil {
		return empty, err
	}
	// Worker strips catalog-owned recovery, failure_handler, and settings blocks
	// before hashing the Code node configuration.
	delete(original, "recovery")
	delete(original, "failure_handler")
	delete(original, "settings")
	// Producer skip_false preserves legacy Code JSON; remove only exact authored false.
	if original["platform_client"] == false {
		delete(original, "platform_client")
	}
	actual, err := codeDebugJSONObject([]byte(configurationJSON))
	if err != nil || !reflect.DeepEqual(original, actual) || original["type"] != "code" {
		return empty, ErrContentUnauthorized
	}
	hash := sha256.New()
	hash.Write([]byte("elitea.graph.code.config.v1\x00"))
	hash.Write([]byte(configurationJSON))
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return ReadSavedCodeDeclaration(policy, digest)
}

// ReadSavedCodeDeclaration reconstructs only immutable saved semantics. The digest
// must come from an original visit that already matched exact Rust serde bytes.
// This function does not independently authorize that digest or a current claim.
func ReadSavedCodeDeclaration(policy []byte, validatedConfigurationDigest [32]byte) (SavedCodeDeclaration, error) {
	empty := SavedCodeDeclaration{}
	if len(policy) == 0 || len(policy) > 2*1024*1024 {
		return empty, ErrContentRejected
	}
	original, err := codeDebugJSONObject(policy)
	if err != nil || original["type"] != "code" {
		return empty, ErrContentRejected
	}
	for key := range original {
		switch key {
		case "id", "type", "language", "dependencies", "package_lock", "code", "input", "output", "structured_output", "debug", "transition", "workspace", "platform_client", "recovery", "failure_handler", "settings":
		default:
			// Preserve unknown saved bytes in inspection; never infer an admitted
			// typed Code declaration from a matching arbitrary JSON object.
			return empty, ErrContentRejected
		}
	}
	id, ok := original["id"].(string)
	if !ok || !codeDebugNodeID(id) {
		return empty, ErrContentRejected
	}
	recovery, _ := json.Marshal(original["recovery"])
	handler, _ := json.Marshal(original["failure_handler"])
	_, hasRecovery := original["recovery"]
	_, hasHandler := original["failure_handler"]
	if !hasRecovery {
		recovery = nil
	}
	if !hasHandler {
		handler = nil
	}
	var settingsJSON json.RawMessage
	var settingsRetryOnFail bool
	var settingsMaxTries uint16
	var settingsTimeoutSeconds uint32
	if rawSettings, hasSettings := original["settings"]; hasSettings {
		encoded, err := json.Marshal(rawSettings)
		if err != nil {
			return empty, ErrContentRejected
		}
		nonEmpty, retryOnFail, maxTries, timeoutSeconds, err := parseSavedCodeSettings(encoded, id)
		if err != nil {
			return empty, ErrContentRejected
		}
		if nonEmpty && (hasRecovery || hasHandler) {
			return empty, ErrContentRejected
		}
		if nonEmpty {
			settingsJSON = encoded
			settingsRetryOnFail = retryOnFail
			settingsMaxTries = maxTries
			settingsTimeoutSeconds = timeoutSeconds
		}
	}
	for _, key := range []string{"debug", "structured_output"} {
		if _, ok := original[key].(bool); !ok {
			return empty, ErrContentRejected
		}
	}
	platformClient := false
	if raw, present := original["platform_client"]; present {
		value, ok := raw.(bool)
		if !ok {
			return empty, ErrContentRejected
		}
		platformClient = value
	}
	for _, key := range []string{"input", "output"} {
		values, ok := original[key].([]any)
		if !ok || len(values) > 256 {
			return empty, ErrContentRejected
		}
		for _, value := range values {
			if _, ok := value.(string); !ok {
				return empty, ErrContentRejected
			}
		}
	}
	var saved struct {
		Language         string          `json:"language"`
		Source           json.RawMessage `json:"code"`
		Input            []string        `json:"input"`
		Output           []string        `json:"output"`
		StructuredOutput bool            `json:"structured_output"`
		Debug            bool            `json:"debug"`
		Workspace        json.RawMessage `json:"workspace"`
	}
	if json.Unmarshal(policy, &saved) != nil || (saved.Language != "python" && saved.Language != "javascript" && saved.Language != "typescript" && saved.Language != "rust") {
		return empty, ErrContentRejected
	}
	var source struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	rawSource, err := codeDebugJSONObject(saved.Source)
	if err != nil || len(rawSource) != 2 {
		return empty, ErrContentRejected
	}
	if _, ok := rawSource["value"].(string); !ok {
		return empty, ErrContentRejected
	}
	if strictCodeDebugJSON(saved.Source, &source) != nil || (source.Type != "fixed" && source.Type != "variable" && source.Type != "fstring") {
		return empty, ErrContentRejected
	}
	if len(source.Value) > 256*1024 {
		return empty, ErrContentRejected
	}
	return SavedCodeDeclaration{ConfigurationDigest: validatedConfigurationDigest, Language: saved.Language, Source: saved.Source, Input: saved.Input, Output: saved.Output, StructuredOutput: saved.StructuredOutput, Debug: saved.Debug, PlatformClient: platformClient, Workspace: saved.Workspace, Recovery: recovery, FailureHandler: handler, Settings: settingsJSON, SettingsRetryOnFail: settingsRetryOnFail, SettingsMaxTries: settingsMaxTries, SettingsTimeoutSeconds: settingsTimeoutSeconds}, nil
}

const (
	savedCodeSettingsDefaultTries = 3
	savedCodeSettingsMinTries     = 2
	savedCodeSettingsMaxTries     = 5
	savedCodeSettingsMinWaitMs    = 100
	savedCodeSettingsMaxWaitMs    = 300_000
	savedCodeSettingsMinTimeoutMs = 1_000
	savedCodeSettingsMaxTimeoutMs = 900_000
	savedCodeSettingsMaxSafeInt   = int64(1<<53 - 1)
)

func derefSavedCodeYAML(node *yaml.Node) (*yaml.Node, error) {
	seen := map[*yaml.Node]bool{}
	for node != nil && node.Kind == yaml.AliasNode {
		if seen[node] || len(seen) > 64 {
			return nil, ErrContentRejected
		}
		seen[node] = true
		node = node.Alias
	}
	return node, nil
}

// normalizeSavedCodeSettingsYAML closes cross-layer parser differentials
// (SEC-5B1B-04): rejects YAML whole-number floats for integer settings before
// JSON marshaling and normalizes `error_transition` identically to
// `pipelinelimits.graphIDScalar`.
func normalizeSavedCodeSettingsYAML(node *yaml.Node, fields map[string]any) error {
	rawSettings, present := fields["settings"]
	if !present {
		return nil
	}
	root, err := derefSavedCodeYAML(node)
	if err != nil || root == nil || root.Kind != yaml.MappingNode {
		return ErrContentRejected
	}
	var settingsNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, err := derefSavedCodeYAML(root.Content[i])
		if err != nil || k == nil {
			return ErrContentRejected
		}
		if k.Kind == yaml.ScalarNode && k.Value == "settings" {
			settingsNode, err = derefSavedCodeYAML(root.Content[i+1])
			if err != nil {
				return ErrContentRejected
			}
			break
		}
	}
	if settingsNode == nil || settingsNode.Kind != yaml.MappingNode {
		return ErrContentRejected
	}
	settingsMap, ok := rawSettings.(map[string]any)
	if !ok {
		return ErrContentRejected
	}
	for i := 0; i+1 < len(settingsNode.Content); i += 2 {
		k, err := derefSavedCodeYAML(settingsNode.Content[i])
		v, verr := derefSavedCodeYAML(settingsNode.Content[i+1])
		if err != nil || verr != nil || k == nil || v == nil || k.Kind != yaml.ScalarNode {
			return ErrContentRejected
		}
		switch k.Value {
		case "max_tries", "wait_between_tries_ms", "timeout_ms":
			if v.Kind == yaml.ScalarNode && v.ShortTag() == "!!null" {
				continue
			}
			if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!int" {
				return ErrContentRejected
			}
		case "error_transition":
			if v.Kind == yaml.ScalarNode && v.ShortTag() == "!!null" {
				continue
			}
			if v.Kind != yaml.ScalarNode {
				return ErrContentRejected
			}
			switch v.ShortTag() {
			case "!!str":
				settingsMap["error_transition"] = normalizeCodeDebugID(v.Value)
			case "!!int":
				var iv int64
				if v.Decode(&iv) != nil || iv > savedCodeSettingsMaxSafeInt || iv < -savedCodeSettingsMaxSafeInt {
					return ErrContentRejected
				}
				settingsMap["error_transition"] = strconv.FormatInt(iv, 10)
			default:
				return ErrContentRejected
			}
		}
	}
	return nil
}

// parseSavedCodeSettings strictly validates a Code node's saved `settings:` JSON
// block against the pipeline-node-settings-v1 contract. Fails closed on unknown
// keys, non-integer numbers, out-of-range values, self-transition, or invalid
// field couplings.
func parseSavedCodeSettings(encoded []byte, nodeID string) (nonEmpty bool, retryOnFail bool, maxTries uint16, timeoutSeconds uint32, err error) {
	if len(encoded) == 0 || len(encoded) > 16*1024 {
		return false, false, 0, 0, ErrContentRejected
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var raw any
	if decoder.Decode(&raw) != nil || decoder.More() {
		return false, false, 0, 0, ErrContentRejected
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return false, false, 0, 0, ErrContentRejected
	}
	fields, ok := raw.(map[string]any)
	if !ok {
		return false, false, 0, 0, ErrContentRejected
	}
	if len(fields) == 0 {
		return false, false, 0, 0, nil
	}
	onError := "stop"
	hasMaxTries := false
	var parsedMaxTries int64
	hasWait := false
	hasErrorTransition := false
	for key, value := range fields {
		switch key {
		case "retry_on_fail":
			v, ok := value.(bool)
			if !ok {
				return false, false, 0, 0, ErrContentRejected
			}
			retryOnFail = v
		case "always_output_data", "execute_once":
			if _, ok := value.(bool); !ok {
				return false, false, 0, 0, ErrContentRejected
			}
		case "max_tries":
			if value != nil {
				v, ok := savedCodeExactInt64(value)
				if !ok || v < savedCodeSettingsMinTries || v > savedCodeSettingsMaxTries {
					return false, false, 0, 0, ErrContentRejected
				}
				hasMaxTries = true
				parsedMaxTries = v
			}
		case "wait_between_tries_ms":
			if value != nil {
				v, ok := savedCodeExactInt64(value)
				if !ok || v < savedCodeSettingsMinWaitMs || v > savedCodeSettingsMaxWaitMs {
					return false, false, 0, 0, ErrContentRejected
				}
				hasWait = true
			}
		case "timeout_ms":
			if value != nil {
				v, ok := savedCodeExactInt64(value)
				if !ok || v < savedCodeSettingsMinTimeoutMs || v > savedCodeSettingsMaxTimeoutMs {
					return false, false, 0, 0, ErrContentRejected
				}
				timeoutSeconds = uint32((v + 999) / 1000)
			}
		case "on_error":
			v, ok := value.(string)
			if !ok || (v != "stop" && v != "continue" && v != "error_output") {
				return false, false, 0, 0, ErrContentRejected
			}
			onError = v
		case "error_transition":
			if value != nil {
				target, ok := value.(string)
				if !ok || !codeDebugNodeID(target) || (target != "END" && target == nodeID) {
					return false, false, 0, 0, ErrContentRejected
				}
				hasErrorTransition = true
			}
		default:
			return false, false, 0, 0, ErrContentRejected
		}
	}
	if !retryOnFail && (hasMaxTries || hasWait) {
		return false, false, 0, 0, ErrContentRejected
	}
	if onError == "error_output" && !hasErrorTransition {
		return false, false, 0, 0, ErrContentRejected
	}
	if onError != "error_output" && hasErrorTransition {
		return false, false, 0, 0, ErrContentRejected
	}
	if retryOnFail {
		if hasMaxTries {
			maxTries = uint16(parsedMaxTries)
		} else {
			maxTries = savedCodeSettingsDefaultTries
		}
	}
	return true, retryOnFail, maxTries, timeoutSeconds, nil
}

func savedCodeExactInt64(value any) (int64, bool) {
	num, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	text := num.String()
	if text == "" {
		return 0, false
	}
	for i := 0; i < len(text); i++ {
		if i == 0 && text[i] == '-' {
			continue
		}
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// Use only instructions returned by immutable root input or registered saved-child lookup.
func OriginalSavedCodePolicy(instructions, yamlSHA256, nodeID string) ([]byte, error) {
	return ParseSavedCodeDocument(instructions).SavedCodePolicy(yamlSHA256, nodeID)
}

// SavedCodePolicy is OriginalSavedCodePolicy on the parsed document.
func (d *SavedCodeDocument) SavedCodePolicy(yamlSHA256, nodeID string) ([]byte, error) {
	if !debugHex(yamlSHA256) || !codeDebugNodeID(nodeID) || d.sha != yamlSHA256 {
		return nil, ErrContentUnauthorized
	}
	nodes, err := d.Nodes()
	if err != nil {
		return nil, ErrContentUnauthorized
	}
	var selected *yaml.Node
	seen := map[string]bool{}
	for _, node := range nodes.Content {
		fields, err := savedCodeShallowFields(node)
		if err != nil {
			return nil, ErrContentUnauthorized
		}
		kind, err := savedCodeScalar(fields["type"])
		if err != nil {
			return nil, ErrContentUnauthorized
		}
		if kind != "code" {
			continue
		}
		id, err := savedCodeScalar(fields["id"])
		if err != nil {
			return nil, ErrContentUnauthorized
		}
		id = normalizeCodeDebugID(id)
		if !codeDebugNodeID(id) || seen[id] {
			return nil, ErrContentUnauthorized
		}
		seen[id] = true
		if id == nodeID {
			selected = node
		}
	}
	if selected == nil {
		return nil, ErrContentUnauthorized
	}
	_, policy, err := decodeSavedCodePolicy(selected)
	if err != nil {
		return nil, ErrContentUnauthorized
	}
	return policy, nil
}

// Root declaration lookup excludes nodes structurally owned by Map or Parallel.
// Registered child lookup uses OriginalSavedCodePolicy after exact AllowsNode checks.
// This establishes declaration membership, not an active graph frontier or a grant.
func OriginalRootSavedCodePolicy(instructions, yamlSHA256, nodeID string) ([]byte, error) {
	return ParseSavedCodeDocument(instructions).RootSavedCodePolicy(yamlSHA256, nodeID)
}

// RootSavedCodePolicy is OriginalRootSavedCodePolicy on the parsed document.
func (d *SavedCodeDocument) RootSavedCodePolicy(yamlSHA256, nodeID string) ([]byte, error) {
	policy, err := d.SavedCodePolicy(yamlSHA256, nodeID)
	if err != nil {
		return nil, err
	}
	nodes, err := d.Nodes()
	if err != nil {
		return nil, ErrContentUnauthorized
	}
	seen := map[string]bool{}
	for _, node := range nodes.Content {
		fields, err := savedCodeShallowFields(node)
		if err != nil {
			return nil, ErrContentUnauthorized
		}
		id, err := savedCodeScalar(fields["id"])
		if err != nil {
			return nil, ErrContentUnauthorized
		}
		id = normalizeCodeDebugID(id)
		if !codeDebugNodeID(id) || seen[id] {
			return nil, ErrContentUnauthorized
		}
		seen[id] = true
		kind, err := savedCodeScalar(fields["type"])
		if err != nil {
			return nil, ErrContentUnauthorized
		}
		switch kind {
		case "map":
			worker, err := savedCodeScalar(fields["worker"])
			if err != nil || !codeDebugNodeID(normalizeCodeDebugID(worker)) {
				return nil, ErrContentUnauthorized
			}
			if normalizeCodeDebugID(worker) == nodeID {
				return nil, ErrContentUnauthorized
			}
		case "parallel":
			branches, err := savedCodeResolvedNode(fields["branches"])
			if err != nil || branches.Kind != yaml.SequenceNode || len(branches.Content) > 64 {
				return nil, ErrContentUnauthorized
			}
			for _, branch := range branches.Content {
				item, err := savedCodeShallowFields(branch)
				if err != nil {
					return nil, ErrContentUnauthorized
				}
				owned, err := savedCodeScalar(item["node"])
				if err != nil || !codeDebugNodeID(normalizeCodeDebugID(owned)) {
					return nil, ErrContentUnauthorized
				}
				if normalizeCodeDebugID(owned) == nodeID {
					return nil, ErrContentUnauthorized
				}
			}
		}
	}
	return policy, nil
}
