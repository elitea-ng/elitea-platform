package pipelinedraft

// textpatch.go — Edit with AI writes its change into the saved text, not into a
// re-rendered copy. The document is read as a yaml.Node tree only to find where
// each node, each state entry and the entry point sit; then just the lines of
// the parts that changed are replaced. Every other line keeps its bytes:
// comments, key order, quoting, `zip: 00123`, `0o17`, `1.0`, dates, spacing.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// UnpatchableError says a document cannot be patched line by line without the
// risk of changing something else. The caller refuses before a completion.
type UnpatchableError struct{ Reason string }

func (e *UnpatchableError) Error() string {
	return "the pipeline text cannot be edited safely: " + e.Reason
}

func unpatchable(format string, args ...any) error {
	return &UnpatchableError{Reason: fmt.Sprintf(format, args...)}
}

// IsUnpatchable reports an UnpatchableError.
func IsUnpatchable(err error) bool {
	var target *UnpatchableError
	return errors.As(err, &target)
}

type textDoc struct {
	lines    []string
	root     *yaml.Node
	rootKeys map[string]int // key -> index of the key node in root.Content
	nodesSeq *yaml.Node
	stateMap *yaml.Node // nil when absent or empty
}

func isBlock(n *yaml.Node) bool { return n.Style&yaml.FlowStyle == 0 }

func refuseAnchors(n *yaml.Node) error {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Tag == "!!merge" {
		return unpatchable("it uses an anchor, an alias or a merge key")
	}
	for _, child := range n.Content {
		if err := refuseAnchors(child); err != nil {
			return err
		}
	}
	return nil
}

func openText(raw string) (*textDoc, error) {
	if strings.Contains(raw, "\r") {
		return nil, unpatchable("it has Windows line endings")
	}
	decoder := yaml.NewDecoder(strings.NewReader(raw))
	var doc yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return nil, unpatchable("it is not valid YAML")
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, unpatchable("it holds more than one YAML document")
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || !isBlock(doc.Content[0]) {
		return nil, unpatchable("its top level is not a block mapping")
	}
	root := doc.Content[0]
	if err := refuseAnchors(root); err != nil {
		return nil, err
	}
	d := &textDoc{root: root, rootKeys: map[string]int{}}
	for at := 0; at+1 < len(root.Content); at += 2 {
		d.rootKeys[root.Content[at].Value] = at
	}
	nodesAt, ok := d.rootKeys["nodes"]
	if !ok {
		return nil, unpatchable("it has no nodes list")
	}
	d.nodesSeq = root.Content[nodesAt+1]
	if d.nodesSeq.Kind != yaml.SequenceNode || !isBlock(d.nodesSeq) || len(d.nodesSeq.Content) == 0 {
		return nil, unpatchable("its nodes are not a block list")
	}
	for _, item := range d.nodesSeq.Content {
		if item.Kind != yaml.MappingNode || !isBlock(item) {
			return nil, unpatchable("a node is not a block mapping")
		}
	}
	if at, ok := d.rootKeys["state"]; ok {
		state := root.Content[at+1]
		switch {
		case state.Kind == yaml.MappingNode && isBlock(state) && len(state.Content) > 0:
			d.stateMap = state
		case state.Kind == yaml.MappingNode && len(state.Content) == 0, state.Kind == yaml.ScalarNode && state.Tag == "!!null":
		default:
			return nil, unpatchable("its state is not a block mapping")
		}
	}
	d.lines = strings.SplitAfter(raw, "\n")
	if n := len(d.lines); n > 0 && d.lines[n-1] == "" {
		d.lines = d.lines[:n-1]
	}
	if n := len(d.lines); n > 0 && !strings.HasSuffix(d.lines[n-1], "\n") {
		d.lines[n-1] += "\n"
	}
	return d, nil
}

// CheckPatchable says whether Edit with AI can patch the text of a pipeline.
func CheckPatchable(raw string) error {
	_, err := openText(raw)
	return err
}

func indentOf(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

func isBlank(line string) bool { return strings.TrimSpace(line) == "" }

func isComment(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "#") }

// withHead moves a start line up over the comment lines right above it.
func (d *textDoc) withHead(line, indent int) int {
	for line > 0 && isComment(d.lines[line-1]) && indentOf(d.lines[line-1]) <= indent {
		line--
	}
	return line
}

// contentEnd is the end of the last content line of [from, to): the blank and
// comment lines after it stay where they are.
func (d *textDoc) contentEnd(from, to, indent int) int {
	for to > from+1 && (isBlank(d.lines[to-1]) || (isComment(d.lines[to-1]) && indentOf(d.lines[to-1]) <= indent)) {
		to--
	}
	return to
}

// span is where one entry of a block list or mapping sits in the lines.
type span struct {
	head    int // first line, with the comments above it
	first   int // the dash line or the key line
	content int // end of the content (exclusive)
	indent  int
}

func (d *textDoc) blockEnd(parentKey string) int {
	at := d.rootKeys[parentKey]
	if at+2 < len(d.root.Content) {
		next := d.root.Content[at+2]
		return d.withHead(next.Line-1, next.Column-1)
	}
	return len(d.lines)
}

func (d *textDoc) itemSpans() ([]span, error) {
	items := d.nodesSeq.Content
	spans := make([]span, len(items))
	for at, item := range items {
		line := item.Line - 1
		switch {
		case line < len(d.lines) && strings.HasPrefix(strings.TrimSpace(d.lines[line]), "-"):
		case line > 0 && strings.TrimSpace(d.lines[line-1]) == "-":
			line--
		default:
			return nil, unpatchable("a node does not start with a dash")
		}
		spans[at] = span{first: line, indent: indentOf(d.lines[line])}
		spans[at].head = d.withHead(line, spans[at].indent)
	}
	end := d.blockEnd("nodes")
	for at := range spans {
		to := end
		if at+1 < len(spans) {
			to = spans[at+1].head
		}
		spans[at].content = d.contentEnd(spans[at].first, to, spans[at].indent)
	}
	return spans, nil
}

func (d *textDoc) stateSpans() []span {
	if d.stateMap == nil {
		return nil
	}
	n := len(d.stateMap.Content) / 2
	spans := make([]span, n)
	for at := 0; at < n; at++ {
		key := d.stateMap.Content[at*2]
		spans[at] = span{first: key.Line - 1, indent: key.Column - 1}
		spans[at].head = d.withHead(spans[at].first, spans[at].indent)
	}
	end := d.blockEnd("state")
	for at := range spans {
		to := end
		if at+1 < n {
			to = spans[at+1].head
		}
		spans[at].content = d.contentEnd(spans[at].first, to, spans[at].indent)
	}
	return spans
}

type lineEdit struct {
	from, to int
	text     string
}

func (d *textDoc) apply(edits []lineEdit) string {
	sort.SliceStable(edits, func(i, j int) bool {
		if edits[i].from != edits[j].from {
			return edits[i].from > edits[j].from
		}
		return edits[i].to > edits[j].to
	})
	lines := append([]string(nil), d.lines...)
	for _, edit := range edits {
		var insert []string
		if edit.text != "" {
			insert = strings.SplitAfter(edit.text, "\n")
			if insert[len(insert)-1] == "" {
				insert = insert[:len(insert)-1]
			}
		}
		lines = append(lines[:edit.from], append(insert, lines[edit.to:]...)...)
	}
	return strings.Join(lines, "")
}

func encodeIndented(node *yaml.Node, indent int) (string, error) {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(node); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	if indent == 0 {
		return buf.String(), nil
	}
	pad := strings.Repeat(" ", indent)
	var out strings.Builder
	for _, line := range strings.SplitAfter(buf.String(), "\n") {
		if strings.TrimSpace(line) != "" {
			out.WriteString(pad)
		}
		out.WriteString(line)
	}
	return out.String(), nil
}

func scalar(value string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: value} }

// valueNode encodes a Go value as a node; a collection keeps the flow style of
// the node it replaces.
func valueNode(value any, like *yaml.Node) (*yaml.Node, error) {
	var node yaml.Node
	if err := node.Encode(value); err != nil {
		return nil, err
	}
	if like != nil && isFlowCollection(like) && (node.Kind == yaml.MappingNode || node.Kind == yaml.SequenceNode) {
		node.Style |= yaml.FlowStyle
	}
	if like != nil && node.Kind == yaml.ScalarNode {
		node.LineComment = like.LineComment
	}
	return &node, nil
}

func isFlowCollection(n *yaml.Node) bool {
	return (n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode) && !isBlock(n)
}

// orderedMapping makes a mapping node with the leading keys first, then the
// rest sorted.
func orderedMapping(m map[string]any, leading ...string) (*yaml.Node, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	done := map[string]bool{}
	add := func(key string) error {
		value, err := valueNode(m[key], nil)
		if err != nil {
			return err
		}
		node.Content = append(node.Content, scalar(key), value)
		done[key] = true
		return nil
	}
	for _, key := range leading {
		if _, ok := m[key]; ok {
			if err := add(key); err != nil {
				return nil, err
			}
		}
	}
	rest := make([]string, 0, len(m))
	for key := range m {
		if !done[key] {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	for _, key := range rest {
		if err := add(key); err != nil {
			return nil, err
		}
	}
	return node, nil
}

func JSONEqual(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && bytes.Equal(left, right)
}

func pairIndex(m *yaml.Node, key string) int {
	for at := 0; at+1 < len(m.Content); at += 2 {
		if m.Content[at].Value == key {
			return at
		}
	}
	return -1
}

// patchValue changes the node tree of a value from old to new and answers the
// node to use. A block mapping or list is patched in place, key by key, so what
// did not change keeps its text; anything else is replaced.
func patchValue(tree *yaml.Node, oldValue, newValue any, depth int) (*yaml.Node, error) {
	if depth < 12 {
		switch newTyped := newValue.(type) {
		case map[string]any:
			oldTyped, ok := oldValue.(map[string]any)
			if ok && tree.Kind == yaml.MappingNode && isBlock(tree) {
				return tree, patchMapping(tree, oldTyped, newTyped, depth)
			}
		case []any:
			oldTyped, ok := oldValue.([]any)
			if ok && len(oldTyped) == len(newTyped) && tree.Kind == yaml.SequenceNode && isBlock(tree) && len(tree.Content) == len(newTyped) {
				for at := range newTyped {
					if JSONEqual(oldTyped[at], newTyped[at]) {
						continue
					}
					child, err := patchValue(tree.Content[at], oldTyped[at], newTyped[at], depth+1)
					if err != nil {
						return nil, err
					}
					tree.Content[at] = child
				}
				return tree, nil
			}
		}
	}
	return valueNode(newValue, tree)
}

func patchMapping(tree *yaml.Node, oldValue, newValue map[string]any, depth int) error {
	for key := range oldValue {
		if _, kept := newValue[key]; !kept {
			if at := pairIndex(tree, key); at >= 0 {
				tree.Content = append(tree.Content[:at], tree.Content[at+2:]...)
			}
		}
	}
	keys := make([]string, 0, len(newValue))
	for key := range newValue {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		oldItem, had := oldValue[key]
		at := pairIndex(tree, key)
		switch {
		case !had || at < 0:
			value, err := valueNode(newValue[key], nil)
			if err != nil {
				return err
			}
			tree.Content = append(tree.Content, scalar(key), value)
		case !JSONEqual(oldItem, newValue[key]):
			child, err := patchValue(tree.Content[at+1], oldItem, newValue[key], depth+1)
			if err != nil {
				return err
			}
			tree.Content[at+1] = child
		}
	}
	return nil
}

func docNodes(doc *Doc) (map[string]map[string]any, []string) {
	byID, order := nodesByID(doc)
	return byID, order
}

// PatchText writes the difference between base and draft into raw, the text
// base was read from, and answers the new text. Lines of nodes, state entries
// and the entry point that did not change are the same bytes.
func PatchText(raw string, base, draft *Doc) (string, error) {
	d, err := openText(raw)
	if err != nil {
		return "", err
	}
	itemSpans, err := d.itemSpans()
	if err != nil {
		return "", err
	}
	baseNodes, baseOrder := docNodes(base)
	draftNodes, draftOrder := docNodes(draft)
	if len(baseOrder) != len(d.nodesSeq.Content) {
		return "", unpatchable("the nodes of the text and of the parsed document differ")
	}
	var edits []lineEdit
	indexOf := map[string]int{}
	for at, id := range baseOrder {
		indexOf[id] = at
	}
	for _, id := range baseOrder {
		at := indexOf[id]
		item, sp := d.nodesSeq.Content[at], itemSpans[at]
		newNode, kept := draftNodes[id]
		switch {
		case !kept:
			edits = append(edits, lineEdit{from: sp.head, to: sp.content})
		case !JSONEqual(baseNodes[id], newNode):
			item.HeadComment, item.FootComment = "", ""
			if err := patchMapping(item, baseNodes[id], newNode, 0); err != nil {
				return "", err
			}
			text, err := encodeIndented(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{item}}, sp.indent)
			if err != nil {
				return "", err
			}
			edits = append(edits, lineEdit{from: sp.first, to: sp.content, text: text})
		}
	}
	var added strings.Builder
	last := itemSpans[len(itemSpans)-1]
	for _, id := range draftOrder {
		if _, existed := baseNodes[id]; existed {
			continue
		}
		mapping, err := orderedMapping(draftNodes[id], "id", "type")
		if err != nil {
			return "", err
		}
		text, err := encodeIndented(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{mapping}}, last.indent)
		if err != nil {
			return "", err
		}
		added.WriteString(text)
	}
	if added.Len() > 0 {
		edits = append(edits, lineEdit{from: last.content, to: last.content, text: added.String()})
	}
	stateEdits, err := d.stateEdits(base, draft)
	if err != nil {
		return "", err
	}
	edits = append(edits, stateEdits...)
	if base.EntryPoint != draft.EntryPoint {
		edit, err := d.entryEdit(draft.EntryPoint)
		if err != nil {
			return "", err
		}
		edits = append(edits, edit)
	}
	patched := d.apply(edits)
	if err := verifyUntouched(base, draft, patched); err != nil {
		return "", err
	}
	return patched, nil
}

func (d *textDoc) stateEdits(base, draft *Doc) ([]lineEdit, error) {
	if JSONEqual(base.State, draft.State) {
		return nil, nil
	}
	spans := d.stateSpans()
	var edits []lineEdit
	var appended strings.Builder
	names := make([]string, 0, len(draft.State))
	for name := range draft.State {
		names = append(names, name)
	}
	sort.Strings(names)
	existing := map[string]int{}
	if d.stateMap != nil {
		for at := 0; at < len(d.stateMap.Content)/2; at++ {
			existing[d.stateMap.Content[at*2].Value] = at
		}
	}
	for _, name := range names {
		newValue := draft.State[name]
		at, had := existing[name]
		if !had {
			pair := &yaml.Node{Kind: yaml.MappingNode}
			value, err := valueNode(newValue, nil)
			if err != nil {
				return nil, err
			}
			pair.Content = []*yaml.Node{scalar(name), value}
			indent := 2
			if len(spans) > 0 {
				indent = spans[0].indent
			}
			text, err := encodeIndented(pair, indent)
			if err != nil {
				return nil, err
			}
			appended.WriteString(text)
			continue
		}
		oldValue := base.State[name]
		if JSONEqual(oldValue, newValue) {
			continue
		}
		key, tree := d.stateMap.Content[at*2], d.stateMap.Content[at*2+1]
		patchedValue, err := patchValue(tree, oldValue, newValue, 0)
		if err != nil {
			return nil, err
		}
		key.HeadComment, key.FootComment = "", ""
		pair := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{key, patchedValue}}
		text, err := encodeIndented(pair, spans[at].indent)
		if err != nil {
			return nil, err
		}
		edits = append(edits, lineEdit{from: spans[at].first, to: spans[at].content, text: text})
	}
	for name := range base.State {
		if _, kept := draft.State[name]; !kept {
			if at, had := existing[name]; had {
				edits = append(edits, lineEdit{from: spans[at].head, to: spans[at].content})
			}
		}
	}
	if appended.Len() == 0 {
		return edits, nil
	}
	if len(spans) > 0 {
		last := spans[len(spans)-1]
		return append(edits, lineEdit{from: last.content, to: last.content, text: appended.String()}), nil
	}
	// No block of entries yet: the key line (or a new one before nodes) opens it.
	text := "state:\n" + appended.String()
	if at, ok := d.rootKeys["state"]; ok {
		key := d.root.Content[at]
		return append(edits, lineEdit{from: key.Line - 1, to: key.Line, text: text}), nil
	}
	nodesKey := d.root.Content[d.rootKeys["nodes"]]
	head := d.withHead(nodesKey.Line-1, nodesKey.Column-1)
	return append(edits, lineEdit{from: head, to: head, text: text}), nil
}

func (d *textDoc) entryEdit(entry string) (lineEdit, error) {
	value, err := valueNode(entry, nil)
	if err != nil {
		return lineEdit{}, err
	}
	at, ok := d.rootKeys["entry_point"]
	if !ok {
		nodesKey := d.root.Content[d.rootKeys["nodes"]]
		head := d.withHead(nodesKey.Line-1, nodesKey.Column-1)
		text, err := encodeIndented(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("entry_point"), value}}, 0)
		return lineEdit{from: head, to: head, text: text}, err
	}
	key, old := d.root.Content[at], d.root.Content[at+1]
	if old.Kind != yaml.ScalarNode || old.Line != key.Line {
		return lineEdit{}, unpatchable("the entry point is not a one-line value")
	}
	value.LineComment = old.LineComment
	text, err := encodeIndented(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{scalar("entry_point"), value}}, 0)
	return lineEdit{from: key.Line - 1, to: key.Line, text: text}, err
}

// verifyUntouched is the proof behind "the same bytes": the patched text is read
// again and every node and state entry that no operation changed must read the
// same as before.
func verifyUntouched(base, draft *Doc, patched string) error {
	again, err := ParseDoc(base.Name, base.Description, base.Trigger, patched)
	if err != nil {
		return unpatchable("the patched text does not read back: %v", err)
	}
	againNodes, _ := docNodes(again)
	draftNodes, draftOrder := docNodes(draft)
	if len(draftOrder) != len(againNodes) {
		return unpatchable("the patched text has %d nodes, the draft %d", len(againNodes), len(draftOrder))
	}
	for id, want := range draftNodes {
		if !JSONEqual(want, againNodes[id]) {
			return unpatchable("the node %q does not read back as drafted", id)
		}
	}
	if !JSONEqual(again.State, draft.State) || again.EntryPoint != draft.EntryPoint {
		return unpatchable("the state or the entry point does not read back as drafted")
	}
	return nil
}
