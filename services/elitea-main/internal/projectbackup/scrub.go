package projectbackup

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// WithheldText stands in an archive for a span of free text that looked like a
// secret. It is not shaped like a secret reference, so a restored text does not
// ask the vault for a name.
const WithheldText = "[withheld by backup: looked like a secret]"

const maxScanDepth = 64

// structuralKeys hold a name of the format and never free text: an id, a type,
// a state. Their values are not read for secrets, because a GUID or a hash of
// 32 characters is no credential and would be withheld by mistake.
var structuralKeys = map[string]bool{
	"id": true, "import_uuid": true, "import_version_uuid": true, "entity": true, "type": true,
	"agent_type": true, "status": true, "kind": true, "version_name": true, "entity_type": true,
	"skill": true, "agent": true, "sha256": true, "content_type": true, "cron": true,
	"timezone": true, "written_by_kind": true, "entity_import_uuid": true,
}

// Scrubber is the last layer between the project and the archive. It reads
// every string that goes out and withholds the span that looks like a
// credential, and it records the object and the field, never the text. It fails
// closed: a text that is too long, a value that is too deep, or a detector that
// panics fails the backup (ErrScan); nothing is skipped silently.
type Scrubber struct {
	holds   func(string) bool
	isName  func(string) bool
	record  map[WithheldField]bool
	scanned int
}

// NewScrubber builds a scrubber on the detector of the platform: holds judges a
// text, isName judges the name of a variable or a field.
func NewScrubber(holds func(string) bool, isName func(string) bool) *Scrubber {
	return &Scrubber{holds: holds, isName: isName, record: map[WithheldField]bool{}}
}

// Withheld lists what was cut out, in a stable order.
func (s *Scrubber) Withheld() []WithheldField {
	out := make([]WithheldField, 0, len(s.record))
	for field := range s.record {
		out = append(out, field)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.ObjectType != b.ObjectType {
			return a.ObjectType < b.ObjectType
		}
		if a.ObjectName != b.ObjectName {
			return a.ObjectName < b.ObjectName
		}
		return a.Field < b.Field
	})
	return out
}

// Scanned is the number of strings that were read.
func (s *Scrubber) Scanned() int { return s.scanned }

func (s *Scrubber) judge(text string) (hit bool, err error) {
	defer func() {
		if recover() != nil {
			hit, err = false, ErrScan
		}
	}()
	return s.holds(text), nil
}

func (s *Scrubber) judgeName(name string) (hit bool, err error) {
	defer func() {
		if recover() != nil {
			hit, err = false, ErrScan
		}
	}()
	return s.isName(name), nil
}

// Text returns text with the spans that look like a credential withheld. A span
// is a line; when the lines that are left still hold one (a key that spans
// lines), the whole text is withheld.
func (s *Scrubber) Text(objectType, objectName, field, text string) (string, error) {
	if text == "" {
		return text, nil
	}
	if len(text) > MaxScanBytes || !utf8.ValidString(text) {
		return "", ErrScan
	}
	s.scanned++
	hit, err := s.judge(text)
	if err != nil {
		return "", err
	}
	if !hit {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lineHit, err := s.judge(line)
		if err != nil {
			return "", err
		}
		if lineHit {
			lines[index] = WithheldText
		}
	}
	out := strings.Join(lines, "\n")
	stillHit, err := s.judge(out)
	if err != nil {
		return "", err
	}
	if stillHit {
		out = WithheldText
	}
	s.record[WithheldField{ObjectType: objectType, ObjectName: objectName, Field: field}] = true
	return out, nil
}

// Note records a field that was left out without a scan: the text was too long
// to read whole. The report names the object and the field, never the text.
func (s *Scrubber) Note(objectType, objectName, field string) {
	s.record[WithheldField{ObjectType: objectType, ObjectName: objectName, Field: field}] = true
}

// Variable judges the value of a variable by the name and the value. A name
// that names a secret, or a value that looks like one, withholds the value.
func (s *Scrubber) Variable(objectType, objectName, name, value string) (string, error) {
	if value == "" {
		return value, nil
	}
	nameHit, err := s.judgeName(name)
	if err != nil {
		return "", err
	}
	if nameHit {
		s.record[WithheldField{ObjectType: objectType, ObjectName: objectName, Field: "variable " + name}] = true
		return WithheldText, nil
	}
	return s.Text(objectType, objectName, "variable "+name, value)
}

// Value walks a decoded JSON value and scrubs every string in it. A key that
// names a secret with a string value withholds the value. The path names the
// field in the report, with the keys of the maps.
func (s *Scrubber) Value(objectType, objectName, path string, value any) (any, error) {
	return s.walk(objectType, objectName, path, value, 0)
}

func (s *Scrubber) walk(objectType, objectName, path string, value any, depth int) (any, error) {
	if depth > maxScanDepth {
		return nil, ErrScan
	}
	switch typed := value.(type) {
	case string:
		return s.Text(objectType, objectName, path, typed)
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(typed))
		// A pair of name and value (a variable, a header, a setting row): the
		// name decides for the value.
		pairName, pairValue := "", ""
		if n, ok := typed["name"].(string); ok {
			if v, ok := typed["value"].(string); ok && v != "" {
				pairName, pairValue = n, v
			}
		}
		pairWithheld := false
		if pairName != "" && !strings.HasPrefix(pairValue, "{{secret.") {
			hit, err := s.judgeName(pairName)
			if err != nil {
				return nil, err
			}
			pairWithheld = hit
		}
		for _, key := range keys {
			if pairWithheld && key == "value" {
				s.record[WithheldField{ObjectType: objectType, ObjectName: objectName, Field: path + ".value of " + pairName}] = true
				out[key] = WithheldText
				continue
			}
			child := key
			if path != "" {
				child = path + "." + key
			}
			nested := typed[key]
			if _, isText := nested.(string); isText && structuralKeys[key] {
				out[key] = nested
				continue
			}
			if text, isText := nested.(string); isText && text != "" {
				nameHit, err := s.judgeName(key)
				if err != nil {
					return nil, err
				}
				// A reference to the vault holds no value; keep it.
				if nameHit && !strings.HasPrefix(text, "{{secret.") {
					s.record[WithheldField{ObjectType: objectType, ObjectName: objectName, Field: child}] = true
					out[key] = WithheldText
					continue
				}
			}
			cleaned, err := s.walk(objectType, objectName, child, nested, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = cleaned
		}
		return out, nil
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			cleaned, err := s.walk(objectType, objectName, fmt.Sprintf("%s[%d]", path, index), item, depth+1)
			if err != nil {
				return nil, err
			}
			out[index] = cleaned
		}
		return out, nil
	case []map[string]any:
		list := make([]any, len(typed))
		for index, item := range typed {
			list[index] = item
		}
		return s.walk(objectType, objectName, path, list, depth)
	default:
		return value, nil
	}
}
