package runtimecontracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	schemaDir   = "../../../../libs/jsonschema/runtime/v1"
	resourceURL = "https://schemas.elitea.ai/runtime/v1/"
)

// contractFamilies are the schema families held to the strict rules below.
// Older families keep their own Go tests.
var contractFamilies = []string{"fanout-", "http-action-", "pipeline-node-"}

var fixtureName = regexp.MustCompile(`^(.+)-v([0-9]+)(\.[a-z0-9-]+)?(\.invalid\.[a-z0-9-]+)?\.json$`)

type contractSchema struct {
	id       string
	compiled *jsonschema.Schema
	valid    int
	invalid  int
}

func inFamily(stem string) bool {
	for _, prefix := range contractFamilies {
		if strings.HasPrefix(stem, prefix) {
			return true
		}
	}
	return false
}

func readJSON(t *testing.T, path string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(path, err)
	}
	return value
}

func loadContractSchemas(t *testing.T) map[string]*contractSchema {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(schemaDir, "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	schemas := map[string]*contractSchema{}
	for _, path := range paths {
		stem := strings.TrimSuffix(filepath.Base(path), ".schema.json")
		if !inFamily(stem) {
			continue
		}
		document := readJSON(t, path)
		root, ok := document.(map[string]any)
		if !ok {
			t.Fatal(path, "schema root is not an object")
		}
		if root["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
			t.Fatal(path, "schema must declare draft 2020-12")
		}
		id, _ := root["$id"].(string)
		if !regexp.MustCompile(`^elitea\.[a-z]+\.` + regexp.QuoteMeta(stem) + `\.v[0-9]+$`).MatchString(id) {
			t.Fatal(path, "$id must be elitea.<area>.<stem>.v<N>, got", id)
		}
		lintStrict(t, stem, "#", root, false)
		// Register under the resolved $id so cross-schema $ref by $id resolves
		// regardless of compile order.
		if err := compiler.AddResource(resourceURL+id, document); err != nil {
			t.Fatal(path, err)
		}
		schemas[stem] = &contractSchema{id: id}
	}
	if len(schemas) == 0 {
		t.Fatal("no contract schemas found")
	}
	for stem, schema := range schemas {
		compiled, err := compiler.Compile(resourceURL + schema.id)
		if err != nil {
			t.Fatal(stem, err)
		}
		schema.compiled = compiled
	}
	return schemas
}

func typeIncludes(node map[string]any, name string) bool {
	switch kind := node["type"].(type) {
	case string:
		return kind == name
	case []any:
		for _, item := range kind {
			if item == name {
				return true
			}
		}
	}
	return false
}

var applicatorBranch = regexp.MustCompile(`/(oneOf|anyOf|allOf|not|if|then|else)(/|$)`)

// schemaMaps are keywords whose object values map arbitrary names to schemas,
// so every member is walked whatever its name.
var schemaMaps = map[string]bool{"properties": true, "patternProperties": true, "$defs": true, "dependentSchemas": true}

// lintStrict enforces closed objects and explicit bounds on every typed
// subschema. Data-valued keywords (const, enum) are not walked. A bare
// {"type": ...} inside an applicator branch only narrows a property that is
// bounded where it is defined, so it is not a definition. nameMap is true when
// value maps property names to schemas.
func lintStrict(t *testing.T, stem, at string, value any, nameMap bool) {
	t.Helper()
	switch node := value.(type) {
	case []any:
		for index, item := range node {
			lintStrict(t, stem, at+"/"+jsonIndex(index), item, false)
		}
	case map[string]any:
		if nameMap {
			for name, child := range node {
				lintStrict(t, stem, at+"/"+name, child, false)
			}
			return
		}
		if _, typed := node["type"]; typed && len(node) == 1 && applicatorBranch.MatchString(at) {
			return
		}
		_, constant := node["const"]
		_, enumerated := node["enum"]
		if typeIncludes(node, "object") {
			closed := node["additionalProperties"] == false
			_, named := node["propertyNames"]
			_, capped := node["maxProperties"]
			_, mapLike := node["additionalProperties"].(map[string]any)
			if !closed && (!mapLike || !named || !capped) {
				t.Errorf("%s %s: object must set additionalProperties:false, or a schema with propertyNames and maxProperties", stem, at)
			}
		}
		if typeIncludes(node, "string") && !constant && !enumerated {
			if _, ok := node["maxLength"]; !ok {
				t.Errorf("%s %s: string needs maxLength", stem, at)
			}
		}
		if typeIncludes(node, "array") {
			if _, ok := node["maxItems"]; !ok {
				t.Errorf("%s %s: array needs maxItems", stem, at)
			}
		}
		if typeIncludes(node, "integer") || typeIncludes(node, "number") {
			_, low := node["minimum"]
			_, high := node["maximum"]
			if !low || !high {
				t.Errorf("%s %s: number needs minimum and maximum", stem, at)
			}
		}
		for key, child := range node {
			if key == "const" || key == "enum" || key == "default" || key == "examples" {
				continue
			}
			lintStrict(t, stem, at+"/"+key, child, schemaMaps[key])
		}
	}
}

func jsonIndex(index int) string {
	return strconv.Itoa(index)
}

// canonicalJSON implements the contract canonical form: object keys sorted by
// UTF-8 bytes at every level, compact, numbers kept as their exact text,
// strings escaped only for '"', '\\' and controls below U+0020 (short forms
// for \\b \\t \\n \\f \\r, otherwise \\u00xx), everything else raw UTF-8, no
// trailing newline. encoding/json differs (it always escapes U+2028/U+2029),
// so it is not used for output.
func canonicalJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	if decoder.More() {
		t.Fatal("trailing data")
	}
	var out bytes.Buffer
	writeCanonical(t, &out, value)
	return out.Bytes()
}

func writeCanonical(t *testing.T, out *bytes.Buffer, value any) {
	t.Helper()
	switch typed := value.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		if typed {
			out.WriteString("true")
		} else {
			out.WriteString("false")
		}
	case json.Number:
		out.WriteString(typed.String())
	case string:
		writeCanonicalString(out, typed)
	case []any:
		out.WriteByte('[')
		for index, item := range typed {
			if index > 0 {
				out.WriteByte(',')
			}
			writeCanonical(t, out, item)
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				out.WriteByte(',')
			}
			writeCanonicalString(out, key)
			out.WriteByte(':')
			writeCanonical(t, out, typed[key])
		}
		out.WriteByte('}')
	default:
		t.Fatalf("unexpected JSON value %T", value)
	}
}

func writeCanonicalString(out *bytes.Buffer, value string) {
	out.WriteByte('"')
	for _, character := range value {
		switch character {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\b':
			out.WriteString(`\b`)
		case '\t':
			out.WriteString(`\t`)
		case '\n':
			out.WriteString(`\n`)
		case '\f':
			out.WriteString(`\f`)
		case '\r':
			out.WriteString(`\r`)
		default:
			if character < 0x20 {
				const hexDigits = "0123456789abcdef"
				out.WriteString(`\u00`)
				out.WriteByte(hexDigits[character>>4])
				out.WriteByte(hexDigits[character&0xf])
			} else {
				out.WriteRune(character)
			}
		}
	}
	out.WriteByte('"')
}

func TestRuntimeContractSchemasAndFixtures(t *testing.T) {
	schemas := loadContractSchemas(t)
	paths, err := filepath.Glob(filepath.Join(schemaDir, "fixtures", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		name := filepath.Base(path)
		if !inFamily(name) {
			continue
		}
		match := fixtureName.FindStringSubmatch(name)
		if match == nil || match[3] == ".invalid" {
			t.Errorf("%s: fixture name must be <stem>-v<N>[.<variant>].json or <stem>-v<N>.invalid.<reason>.json", name)
			continue
		}
		schema, ok := schemas[match[1]]
		if !ok {
			t.Errorf("%s: no schema %s.schema.json", name, match[1])
			continue
		}
		if !strings.HasSuffix(schema.id, ".v"+match[2]) {
			t.Errorf("%s: fixture version v%s does not match %s", name, match[2], schema.id)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if canonical := canonicalJSON(t, raw); !bytes.Equal(canonical, raw) {
			t.Errorf("%s: fixture is not canonical JSON (sorted keys, compact, no trailing newline)", name)
		}
		err = schema.compiled.Validate(readJSON(t, path))
		if match[4] == "" {
			schema.valid++
			if err != nil {
				t.Errorf("%s: valid fixture rejected: %v", name, err)
			}
		} else {
			schema.invalid++
			if err == nil {
				t.Errorf("%s: invalid fixture accepted", name)
			}
		}
	}
	for stem, schema := range schemas {
		if schema.valid < 1 || schema.invalid < 2 {
			t.Errorf("%s: needs at least 1 valid and 2 invalid fixtures, has %d/%d", stem, schema.valid, schema.invalid)
		}
	}
}

func lengthPrefixed(value string) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(value)))
	return append(out, value...)
}

func TestFanoutInterruptKeyAndMemberCallIDVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(schemaDir, "fixtures", "fanout-interrupt-key-vectors-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		InterruptKeys []struct {
			Name   string `json:"name"`
			Inputs struct {
				RootThread              string `json:"root_thread"`
				FanoutNodeID            string `json:"fanout_node_id"`
				Step                    uint64 `json:"step"`
				ConfigDigest            string `json:"config_digest"`
				Ordinal                 uint64 `json:"ordinal"`
				ChildThread             string `json:"child_thread"`
				ChildPausedCheckpointID string `json:"child_paused_checkpoint_id"`
				InterruptID             string `json:"interrupt_id"`
				ToolCallID              string `json:"tool_call_id"`
			} `json:"inputs"`
			PreimageHex  string `json:"preimage_hex"`
			InterruptKey string `json:"interrupt_key"`
		} `json:"interrupt_keys"`
		MemberCallIDs []struct {
			ChildThread string `json:"child_thread"`
			CallID      string `json:"call_id"`
		} `json:"member_call_ids"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.InterruptKeys) == 0 || len(fixture.MemberCallIDs) == 0 {
		t.Fatal("empty vectors")
	}
	for _, vector := range fixture.InterruptKeys {
		in := vector.Inputs
		preimage := []byte("elitea.graph.fanout-interrupt.v1\x00")
		preimage = append(preimage, lengthPrefixed(in.RootThread)...)
		preimage = append(preimage, lengthPrefixed(in.FanoutNodeID)...)
		preimage = binary.BigEndian.AppendUint64(preimage, in.Step)
		preimage = append(preimage, lengthPrefixed(in.ConfigDigest)...)
		preimage = binary.BigEndian.AppendUint64(preimage, in.Ordinal)
		preimage = append(preimage, lengthPrefixed(in.ChildThread)...)
		preimage = append(preimage, lengthPrefixed(in.ChildPausedCheckpointID)...)
		preimage = append(preimage, lengthPrefixed(in.InterruptID)...)
		preimage = append(preimage, lengthPrefixed(in.ToolCallID)...)
		if hex.EncodeToString(preimage) != vector.PreimageHex {
			t.Errorf("%s: preimage differs", vector.Name)
		}
		sum := sha256.Sum256(preimage)
		if hex.EncodeToString(sum[:]) != vector.InterruptKey {
			t.Errorf("%s: interrupt_key differs", vector.Name)
		}
	}
	for _, vector := range fixture.MemberCallIDs {
		sum := sha256.Sum256(append([]byte("elitea.graph.fanout-member-call.v1\x00"), lengthPrefixed(vector.ChildThread)...))
		if "fo1_"+hex.EncodeToString(sum[:]) != vector.CallID {
			t.Errorf("member call_id differs for %s", vector.ChildThread)
		}
	}
}

func TestFanoutDecisionDigestsInFetchFixtures(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(schemaDir, "fixtures", "fanout-interrupt-fetch-v1*.json"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, path := range paths {
		if strings.Contains(filepath.Base(path), ".invalid.") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Decisions []map[string]json.RawMessage `json:"decisions"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, decision := range fixture.Decisions {
			bound := map[string]json.RawMessage{}
			for _, key := range []string{"action", "credential_ref", "interrupt_key", "request_id", "revision", "value"} {
				bound[key] = decision[key]
			}
			encoded, err := json.Marshal(bound)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(canonicalJSON(t, encoded))
			var want string
			if err := json.Unmarshal(decision["decision_sha256"], &want); err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(sum[:]) != want {
				t.Errorf("%s: decision_sha256 differs", filepath.Base(path))
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no decision digests checked")
	}
}

// TestHTTPActionRenderVectorsAreSelfConsistent checks the stated digests and
// encodings of every successful render vector. The renderer itself is Wave 2;
// this keeps the vectors honest until then.
func TestHTTPActionRenderVectorsAreSelfConsistent(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(schemaDir, "fixtures", "http-action-render-vectors-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Vectors []struct {
			ID     string `json:"id"`
			Expect struct {
				OK *struct {
					BodyB64       string `json:"body_b64"`
					BodySHA256    string `json:"body_sha256"`
					BodyUTF8      string `json:"body_utf8"`
					RequestWire   string `json:"request_wire"`
					RequestDigest string `json:"request_digest"`
				} `json:"ok"`
			} `json:"expect"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, vector := range fixture.Vectors {
		ok := vector.Expect.OK
		if ok == nil {
			continue
		}
		body, err := base64.StdEncoding.DecodeString(ok.BodyB64)
		if err != nil {
			t.Fatal(vector.ID, err)
		}
		if string(body) != ok.BodyUTF8 {
			t.Errorf("%s: body_b64 and body_utf8 differ", vector.ID)
		}
		bodySum := sha256.Sum256(body)
		if hex.EncodeToString(bodySum[:]) != ok.BodySHA256 {
			t.Errorf("%s: body_sha256 differs", vector.ID)
		}
		if !bytes.Equal(canonicalJSON(t, []byte(ok.RequestWire)), []byte(ok.RequestWire)) {
			t.Errorf("%s: request_wire is not canonical JSON", vector.ID)
		}
		wireSum := sha256.Sum256([]byte(ok.RequestWire))
		if hex.EncodeToString(wireSum[:]) != ok.RequestDigest {
			t.Errorf("%s: request_digest differs", vector.ID)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no successful render vectors")
	}
}

// The node-recovery receipt has its own domain tests; this keeps the JSON
// schema and the shared golden vectors from drifting apart.
func TestNodeRecoveryRequiredSchemaMatchesSharedVectors(t *testing.T) {
	document := readJSON(t, filepath.Join(schemaDir, "node-recovery-required.schema.json"))
	// The thread pattern uses the ECMA \u escape, which this Go engine cannot
	// compile. The domain test covers the thread rule, so only the pattern is
	// dropped here; every other keyword is validated against the vectors.
	properties := document.(map[string]any)["properties"].(map[string]any)
	delete(properties["graph_thread"].(map[string]any), "pattern")
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(resourceURL+"node-recovery-required.schema.json", document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(resourceURL + "node-recovery-required.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(schemaDir, "fixtures", "node-recovery-required-v1*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if canonical := canonicalJSON(t, raw); !bytes.Equal(canonical, raw) {
			t.Errorf("%s: vector is not canonical JSON", filepath.Base(path))
		}
		err = schema.Validate(readJSON(t, path))
		invalid := strings.Contains(filepath.Base(path), ".invalid.")
		if invalid && err == nil {
			t.Errorf("%s: invalid vector accepted by the schema", filepath.Base(path))
		}
		if !invalid && err != nil {
			t.Errorf("%s: valid vector rejected by the schema: %v", filepath.Base(path), err)
		}
	}
}

// TestFanoutProgressFixturesHonourFrameRules checks the v1.1 progress-frame
// rules JSON Schema cannot express (contract section 9.1): at most 8192 UTF-8
// bytes of text per frame in total, strictly ascending member ordinals, and
// every ordinal at most fanout_v1.total. Invalid fixtures are excluded: each
// fails the schema for its own named defect.
func TestFanoutProgressFixturesHonourFrameRules(t *testing.T) {
	const maxFrameTextBytes = 8192
	paths, err := filepath.Glob(filepath.Join(schemaDir, "fixtures", "fanout-progress-v1*.json"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, path := range paths {
		if strings.Contains(filepath.Base(path), ".invalid.") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var frame struct {
			FanoutV1 struct {
				Total int `json:"total"`
			} `json:"fanout_v1"`
			Members []struct {
				Ordinal int    `json:"ordinal"`
				Text    string `json:"text"`
			} `json:"members"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(path, err)
		}
		total, previous := 0, 0
		for _, member := range frame.Members {
			if member.Ordinal <= previous || member.Ordinal > frame.FanoutV1.Total {
				t.Errorf("%s: member ordinal %d breaks the ascending/total rule", filepath.Base(path), member.Ordinal)
			}
			previous = member.Ordinal
			total += len(member.Text)
		}
		if total > maxFrameTextBytes {
			t.Errorf("%s: %d text bytes exceed %d", filepath.Base(path), total, maxFrameTextBytes)
		}
		checked++
	}
	if checked < 3 {
		t.Fatalf("expected at least 3 valid progress fixtures, found %d", checked)
	}
	contract, err := os.ReadFile("../../../../libs/proto/contracts/fanout-interrupt-decisions-v1.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{"at most 64 members and at most 8192 UTF-8 bytes of `text` in total per frame", "The canonical `error` object is at most **512 bytes**"} {
		if !strings.Contains(string(contract), phrase) {
			t.Errorf("contract no longer says %q; update this test and the schemas with it", phrase)
		}
	}
}

// TestFanoutJoinEntryErrorBoundIsExact proves the schema field bounds make the
// canonical error object at most 512 bytes (contract section 8a): the largest
// valid error is exactly 512 bytes and one more message character is refused.
func TestFanoutJoinEntryErrorBoundIsExact(t *testing.T) {
	schemas := loadContractSchemas(t)
	entry := schemas["fanout-join-entry"].compiled
	build := func(messageChars int) (any, int) {
		errorObject := map[string]any{
			"code":         "a." + strings.Repeat("b", 62),
			"message_safe": strings.Repeat("m", messageChars),
			"support_ref":  strings.Repeat("0", 31) + "1",
		}
		raw, _ := json.Marshal(errorObject)
		size := len(canonicalJSON(t, raw))
		value := map[string]any{"branch_id": "b", "node": "n", "status": "failed", "error": errorObject}
		return value, size
	}
	atLimit, size := build(370)
	if size != 512 || entry.Validate(atLimit) != nil {
		t.Fatalf("largest valid error is %d bytes (want 512) or was refused", size)
	}
	overLimit, size := build(371)
	if size != 513 || entry.Validate(overLimit) == nil {
		t.Fatalf("a %d-byte error was accepted", size)
	}
}

// TestHTTPActionInvocationThreadIDBoundIsExact proves http-action-invocation.schema.json
// matches Worker (HttpActionInvocationV3) and Main (httpaction.MaxThreadIDBytes) at 1024 bytes.
func TestHTTPActionInvocationThreadIDBoundIsExact(t *testing.T) {
	schemas := loadContractSchemas(t)
	invocation := schemas["http-action-invocation"].compiled
	base := readJSON(t, filepath.Join(schemaDir, "fixtures", "http-action-invocation-v3.json")).(map[string]any)

	atLimit := make(map[string]any, len(base))
	for k, v := range base {
		atLimit[k] = v
	}
	atLimit["thread_id"] = strings.Repeat("t", 1024)
	if err := invocation.Validate(atLimit); err != nil {
		t.Fatalf("1024-byte thread_id rejected: %v", err)
	}

	overLimit := make(map[string]any, len(base))
	for k, v := range base {
		overLimit[k] = v
	}
	overLimit["thread_id"] = strings.Repeat("t", 1025)
	if err := invocation.Validate(overLimit); err == nil {
		t.Fatal("1025-byte thread_id accepted")
	}
}
