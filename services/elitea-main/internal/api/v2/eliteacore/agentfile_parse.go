package eliteacore

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// The reader of one agent file for the plan and apply routes. It reads what
// the web import reads (apps/elitea-web/src/features/agent-lifecycle/lib/
// parseAgentMarkdown.ts) with the same limits, and it reads nothing else:
// no anchors or aliases, nesting at most agentFileMaxDepth levels, at most
// agentFileMaxNodes values.

// agentKeyPattern is the rule of the `key` (tenant 0283): 1 to 64 characters,
// lower-case letters, digits, "-" and "_".
var agentKeyPattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// agentFrontMatter is the web reader's pattern.
var agentFrontMatter = regexp.MustCompile(`(?s)^---\s*\r?\n(.*?)\r?\n---[ \t]*(?:\r?\n(.*))?$`)

// agentFile is one file after it was read.
type agentFile struct {
	// Digest is the SHA-256 (hex) of the bytes the caller sent.
	Digest string
	// Front is the front matter as JSON values.
	Front map[string]any
	// Body is the text after the front matter.
	Body string
	Key  string
	// KeyDerived is true when the export made the key from the name.
	KeyDerived  bool
	Name        string
	Description string
	Version     string
	// AgentType is the front matter's `agent_type`, `agent` when absent.
	AgentType string
	// Zip is true for an `.agent.zip`; AvatarFiles counts the files of the
	// zip that are not the agent file.
	Zip         bool
	AvatarFiles int
}

// agentFileError is a file that cannot be read at all.
type agentFileError struct {
	code    string
	path    string
	message string
}

func (e *agentFileError) Error() string { return e.message }

func (e *agentFileError) problem() agentProblem {
	return agentProblem{Code: e.code, Path: e.path, Message: e.message}
}

func unreadable(message string) *agentFileError {
	return &agentFileError{code: problemFileUnreadable, path: "file", message: message}
}

func tooLarge(message string) *agentFileError {
	return &agentFileError{code: problemFileTooLarge, path: "file", message: message}
}

func fileLimitMessage(what string, limit int) string {
	return fmt.Sprintf("%s is larger than %d MiB, which is the import limit.", what, limit>>20)
}

// parseAgentFile reads the bytes of an `.agent.md` or an `.agent.zip`.
func parseAgentFile(content []byte) (*agentFile, *agentFileError) {
	sum := sha256.Sum256(content)
	file := &agentFile{Digest: hex.EncodeToString(sum[:])}
	text := content
	if bytes.HasPrefix(content, []byte("PK\x03\x04")) {
		var failure *agentFileError
		if text, file.AvatarFiles, failure = readAgentZip(content); failure != nil {
			return nil, failure
		}
		file.Zip = true
	}
	if len(text) > agentFileMaxBytes {
		return nil, tooLarge(fileLimitMessage("The agent file", agentFileMaxBytes>>20))
	}
	if failure := readAgentMarkdown(string(text), file); failure != nil {
		return nil, failure
	}
	return file, nil
}

// readAgentZip answers the one agent file of the zip and the number of other
// files. The sizes the zip declares are checked, and every read is bounded
// too, so a zip that lies about its sizes cannot unpack more than the limits.
func readAgentZip(content []byte) ([]byte, int, *agentFileError) {
	archive, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		return nil, 0, unreadable("The zip file cannot be read.")
	}
	if len(archive.File) > agentFileMaxZipEntries {
		return nil, 0, tooLarge(fmt.Sprintf("The zip file holds more than %d files, which is the import limit.", agentFileMaxZipEntries))
	}
	var (
		entry  *zip.File
		others int
		total  uint64
	)
	for _, candidate := range archive.File {
		name := candidate.Name
		if strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
			return nil, 0, unreadable("The zip file holds a file name that is not allowed.")
		}
		if candidate.FileInfo().IsDir() {
			continue
		}
		total += candidate.UncompressedSize64
		if total > agentFileMaxZipTotal {
			return nil, 0, tooLarge(fileLimitMessage("The zip file", agentFileMaxZipTotal>>20))
		}
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".agent.md") || strings.HasSuffix(lower, ".pipeline.md") {
			if entry != nil {
				return nil, 0, unreadable("The zip file holds more than one agent file. A team is not applied here.")
			}
			if candidate.UncompressedSize64 > agentFileMaxBytes {
				return nil, 0, tooLarge(fileLimitMessage("The agent file", agentFileMaxBytes>>20))
			}
			entry = candidate
			continue
		}
		if candidate.UncompressedSize64 > agentFileMaxAvatarBytes {
			return nil, 0, tooLarge(fileLimitMessage(name, agentFileMaxAvatarBytes>>20))
		}
		others++
	}
	if entry == nil {
		return nil, 0, unreadable("The zip file holds no agent file.")
	}
	reader, err := entry.Open()
	if err != nil {
		return nil, 0, unreadable("The zip file cannot be read.")
	}
	defer func() { _ = reader.Close() }()
	text, err := io.ReadAll(io.LimitReader(reader, agentFileMaxBytes+1))
	if err != nil {
		return nil, 0, unreadable("The zip file cannot be read.")
	}
	if len(text) > agentFileMaxBytes {
		return nil, 0, tooLarge(fileLimitMessage("The agent file", agentFileMaxBytes>>20))
	}
	return text, others, nil
}

// readAgentMarkdown splits the front matter from the body and reads the keys
// every route needs.
func readAgentMarkdown(text string, file *agentFile) *agentFileError {
	text = strings.TrimPrefix(text, "\ufeff")
	match := agentFrontMatter.FindStringSubmatch(text)
	if match == nil {
		return unreadable("The file must start with YAML front matter.")
	}
	front, failure := decodeAgentFront(match[1])
	if failure != nil {
		return failure
	}
	if schema, present := front["schema"]; present && schema != nil && schema != agentFileSchema {
		shown := "that value"
		if text, isText := schema.(string); isText && len(text) <= 64 {
			shown = text
		}
		return &agentFileError{
			code: problemSchemaUnsupported, path: "schema",
			message: fmt.Sprintf("This file uses the format %s, which this version cannot read.", shown),
		}
	}
	file.Front, file.Body = front, match[2]
	file.Name, _ = front["name"].(string)
	file.Name = strings.TrimSpace(file.Name)
	file.Description, _ = front["description"].(string)
	file.Version = agentFileVersionDefault
	if version, ok := front["version"].(string); ok && version != "" {
		file.Version = version
	}
	file.AgentType = "agent"
	if kind, ok := front["agent_type"].(string); ok {
		file.AgentType = kind
	}
	file.KeyDerived, _ = front["key_derived"].(bool)
	switch key := front["key"].(type) {
	case nil:
	case string:
		file.Key = key
	default:
		return &agentFileError{code: problemKeyInvalid, path: "key", message: "The key must be text."}
	}
	return nil
}

// decodeAgentFront reads the YAML, refusing what the reader does not read.
func decodeAgentFront(text string) (map[string]any, *agentFileError) {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(text), &document); err != nil {
		return nil, unreadable("The YAML front matter of the file is not valid.")
	}
	count := 0
	if failure := walkAgentYAML(&document, 0, &count); failure != nil {
		return nil, failure
	}
	var decoded any
	if err := document.Decode(&decoded); err != nil {
		return nil, unreadable("The YAML front matter of the file is not valid.")
	}
	normal, err := jsonNormalize(decoded)
	if err != nil {
		return nil, unreadable("The YAML front matter of the file is not valid.")
	}
	front, isMap := normal.(map[string]any)
	if !isMap {
		return nil, unreadable("The YAML front matter of the file must be a mapping.")
	}
	return front, nil
}

// walkAgentYAML checks the depth, the size and the absence of aliases.
func walkAgentYAML(node *yaml.Node, depth int, count *int) *agentFileError {
	*count++
	if *count > agentFileMaxNodes {
		return tooLarge("The YAML front matter of the file holds too many values.")
	}
	if depth > agentFileMaxDepth {
		return unreadable(fmt.Sprintf("The YAML front matter of the file is nested more than %d levels.", agentFileMaxDepth))
	}
	if node.Kind == yaml.AliasNode || node.Alias != nil || node.Anchor != "" {
		return unreadable("The YAML front matter of the file uses anchors or aliases, which are not read.")
	}
	for _, child := range node.Content {
		if failure := walkAgentYAML(child, depth+1, count); failure != nil {
			return failure
		}
	}
	return nil
}

// jsonNormalize takes a decoded YAML value through JSON, so that numbers are
// the numbers the server sees in a request body.
func jsonNormalize(value any) (any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(encoded, &out); err != nil {
		return nil, errors.New("not JSON")
	}
	return out, nil
}
