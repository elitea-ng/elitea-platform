package guidswitch

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// ErrNumberLeft stops the switch: a number sits at a listed path or in a listed
// column, and it names no object and the list says nothing to do about that.
var ErrNumberLeft = errors.New("guidswitch: a number is left where an id belongs")

// ErrShape stops the switch: the value at a listed path is not an id, a list of
// ids or null, so the code does not know how to rewrite it.
var ErrShape = errors.New("guidswitch: the value at a listed path has a form that is not understood")

var (
	guidText   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	digitsText = regexp.MustCompile(`^[0-9]{1,19}$`)
)

// resolver turns a number into a GUID. ok is false for a number without object.
type resolver func(number int64) (guid string, ok bool, err error)

// rewriter rewrites the id values at one path.
type rewriter struct {
	path     JSONPath
	onDelete string
	resolve  resolver
	where    string // for messages
	// Counts, for the detail of the unit.
	Converted, Emptied, Removed, Kept int
	// DeleteRow is set when a value without an object asks for the whole row to
	// go (remove-row).
	DeleteRow bool
	// inner is the path of the ids inside a document that the text at path
	// holds in the form EncodedBase64JSON. Nil for a text that is an id itself.
	inner *JSONPath
}

// rewrite changes the document and reports whether it changed.
func (w *rewriter) rewrite(document []byte) ([]byte, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return nil, false, fmt.Errorf("%s: %w: %v", w.where, ErrShape, err)
	}
	before := w.Converted + w.Emptied + w.Removed
	root, err := w.walk(root, w.path.Segs)
	if err != nil {
		return nil, false, err
	}
	if w.Converted+w.Emptied+w.Removed == before {
		return document, false, nil
	}
	if root == removed {
		root = nil
	}
	out, err := json.Marshal(root)
	return out, true, err
}

func (w *rewriter) walk(node any, segs []Seg) (any, error) {
	if len(segs) == 0 {
		return w.leaf(node)
	}
	seg, rest := segs[0], segs[1:]
	switch {
	case seg.Each:
		items, ok := node.([]any)
		if !ok {
			return node, nil
		}
		kept := items[:0:0]
		for _, item := range items {
			if seg.WhereKey != "" {
				object, isObject := item.(map[string]any)
				if !isObject || object[seg.WhereKey] != seg.WhereValue {
					kept = append(kept, item)
					continue
				}
			}
			next, err := w.walk(item, rest)
			if err != nil {
				return nil, err
			}
			if next == removed {
				continue
			}
			kept = append(kept, next)
		}
		return kept, nil
	case seg.Deep:
		return w.deep(node, seg.Name, rest)
	case seg.Any:
		object, ok := node.(map[string]any)
		if !ok {
			return node, nil
		}
		for key, value := range object {
			next, err := w.walk(value, rest)
			if err != nil {
				return nil, err
			}
			if next == removed {
				delete(object, key)
			} else {
				object[key] = next
			}
		}
		return object, nil
	case seg.Keys:
		return w.keys(node)
	default:
		object, ok := node.(map[string]any)
		if !ok {
			return node, nil
		}
		value, found := object[seg.Name]
		if !found {
			return node, nil
		}
		next, err := w.walk(value, rest)
		if err != nil {
			return nil, err
		}
		if next == removed {
			delete(object, seg.Name)
		} else {
			object[seg.Name] = next
		}
		return object, nil
	}
}

// keys rewrites the keys of an object that are numbers. A key without an object
// can only go with its value: a key cannot be empty.
func (w *rewriter) keys(node any) (any, error) {
	object, ok := node.(map[string]any)
	if !ok {
		return node, nil
	}
	out := make(map[string]any, len(object))
	for key, value := range object {
		if digitsText.MatchString(key) {
			next, err := w.leaf(key)
			if err != nil {
				return nil, err
			}
			if next == removed {
				continue
			}
			text, isText := next.(string)
			if !isText {
				return nil, fmt.Errorf("%s: %w: the key %s cannot be empty", w.where, ErrShape, key)
			}
			key = text
		}
		if _, twice := out[key]; twice {
			return nil, fmt.Errorf("%s: %w: two keys become %s", w.where, ErrShape, key)
		}
		out[key] = value
	}
	return out, nil
}

// deep applies the rest of the path to the value of every key called name, at
// any depth.
func (w *rewriter) deep(node any, name string, rest []Seg) (any, error) {
	switch typed := node.(type) {
	case map[string]any:
		for key, value := range typed {
			if key == name {
				next, err := w.walk(value, rest)
				if err != nil {
					return nil, err
				}
				if next == removed {
					delete(typed, key)
					continue
				}
				value = next
				typed[key] = value
			}
			if isContainer(value) {
				next, err := w.deep(value, name, rest)
				if err != nil {
					return nil, err
				}
				typed[key] = next
			}
		}
		return typed, nil
	case []any:
		for i, item := range typed {
			if isContainer(item) {
				next, err := w.deep(item, name, rest)
				if err != nil {
					return nil, err
				}
				typed[i] = next
			}
		}
		return typed, nil
	}
	return node, nil
}

func isContainer(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

// removed marks an element that leaves its array or object.
var removed = &struct{ gone bool }{true}

// leaf rewrites the value at the end of the path: an id, a list of ids or null.
func (w *rewriter) leaf(value any) (any, error) {
	switch typed := value.(type) {
	case nil:
		return nil, nil
	case []any:
		kept := typed[:0:0]
		for _, item := range typed {
			if _, nested := item.([]any); nested {
				return nil, fmt.Errorf("%s: %w", w.where, ErrShape)
			}
			next, err := w.leaf(item)
			if err != nil {
				return nil, err
			}
			if next == removed {
				continue
			}
			kept = append(kept, next)
		}
		return kept, nil
	case json.Number:
		number, err := typed.Int64()
		if err != nil {
			return nil, fmt.Errorf("%s: %w: %s", w.where, ErrShape, typed)
		}
		return w.convert(number, typed.String(), typed)
	case string:
		if w.inner != nil {
			return w.encoded(typed)
		}
		if guidText.MatchString(typed) {
			return typed, nil
		}
		// An empty text names no object. It goes the way of a number without
		// one, where the list lets such a value be emptied or taken out.
		if typed == "" && w.onDelete == OnSetEmpty {
			w.Emptied++
			return nil, nil
		}
		if typed == "" && w.onDelete == OnRemoveElement {
			w.Removed++
			return removed, nil
		}
		if !digitsText.MatchString(typed) {
			return nil, fmt.Errorf("%s: %w", w.where, ErrShape)
		}
		var number int64
		if _, err := fmt.Sscan(typed, &number); err != nil {
			return nil, fmt.Errorf("%s: %w", w.where, ErrShape)
		}
		return w.convert(number, typed, typed)
	}
	return nil, fmt.Errorf("%s: %w", w.where, ErrShape)
}

func (w *rewriter) convert(number int64, shown string, original any) (any, error) {
	guid, ok, err := w.resolve(number)
	if err != nil {
		return nil, err
	}
	if ok {
		w.Converted++
		return guid, nil
	}
	switch w.onDelete {
	case OnSetEmpty:
		w.Emptied++
		return nil, nil
	case OnRemoveElement:
		w.Removed++
		return removed, nil
	case OnRemoveRow:
		w.DeleteRow = true
		w.Removed++
		return nil, nil
	case OnKeepNumber:
		// The value stays as it was written (a number stays a number, a digit
		// string stays a string); it names no object, and no reader
		// resolves it (frozen definitions of releases).
		w.Kept++
		return original, nil
	}
	return nil, fmt.Errorf("%w: %s holds the number %s and no object has it", ErrNumberLeft, w.where, shown)
}

// encoded rewrites the ids inside a text that holds a JSON document as standard
// base64. An empty text is no document and stays. A text that is not base64, or
// does not decode to one JSON value, stops the switch: the ids in it cannot be
// read, so they cannot be left as they are. A document without a number at the
// inner path is returned as it came, byte for byte.
func (w *rewriter) encoded(text string) (any, error) {
	if text == "" {
		return text, nil
	}
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: the text is not base64", w.where, ErrShape)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("%s: %w: the text is not the base64 of JSON", w.where, ErrShape)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("%s: %w: the decoded text holds more than one JSON value", w.where, ErrShape)
	}
	inside := &rewriter{path: *w.inner, onDelete: w.onDelete, resolve: w.resolve, where: w.where + " (inside the base64)"}
	root, err = inside.walk(root, inside.path.Segs)
	if err != nil {
		return nil, err
	}
	w.Converted += inside.Converted
	w.Emptied += inside.Emptied
	w.Removed += inside.Removed
	w.Kept += inside.Kept
	if inside.DeleteRow {
		w.DeleteRow = true
	}
	if inside.Converted+inside.Emptied+inside.Removed == 0 {
		return text, nil
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	return base64.StdEncoding.EncodeToString(out), nil
}
