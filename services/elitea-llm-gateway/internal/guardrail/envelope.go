package guardrail

// The untrusted-content envelope parser (ADR-0058 decision 3, E1.15 #2563).
//
// The worker wraps untrusted content (tool results, retrieval, skills from
// another project, other participants' messages, sub-agent briefs and
// attached documents) in an envelope. The writer is
// libs/rust/agent-runtime/src/untrusted.rs; its module documentation holds
// the grammar, version 1, and both sides run the vectors in
// libs/rust/agent-runtime/tests/fixtures/untrusted_envelope_vectors.json
// (envelope_conformance_test.go here). In short:
//
//	<untrusted source="..." [from="..." kind="..."] [provenance="..."] [record="..."] [author_is_actor="true"] [step="..."]>
//	CONTENT
//	</untrusted>
//
//	<untrusted-attachment-{16 hex} id="..." name="..." ...>
//	BODY
//	</untrusted-attachment-{16 hex}>
//
// Only the writer's exact form is a marker: the lowercase tag, attributes as
// a single space, a lowercase name, `=` and a double-quoted value, no space
// before `>`. Anything else is plain text: `< untrusted>`, an upper-case tag
// and `&lt;untrusted` (the writer's neutralised form of a delimiter inside
// content). Inside an envelope the first exact closing marker ends it, so an
// envelope written into the content is part of the content. An attachment
// block closes only at the closing tag with its own digest. An envelope with
// no closing marker runs to the end of the part and is flagged
// Unterminated. A header field the parser does not know is parsed and
// ignored.
//
// The parser reads one text part, returns byte offsets into it and copies no
// content (the header values are substrings of the part). It is linear in
// the part's size: a header value stops at the next `<`, so no byte is
// scanned twice by two candidate markers. It returns at most
// MaxEnvelopesPerPart envelopes; the rest of a part past that bound is one
// plain-text segment and Parsed.Capped is set.

import "strings"

// EnvelopeGrammarVersion is the grammar version this parser implements. The
// shared vectors carry the same number.
const EnvelopeGrammarVersion = 1

// MaxEnvelopesPerPart bounds the envelopes one text part yields. A real
// request has one envelope per tool result or message; a part with more is
// not the worker's.
const MaxEnvelopesPerPart = 256

// maxEnvelopeHeaderBytes bounds an opening marker, from its '<' to its '>'
// inclusive: a marker of 4,096 bytes is an envelope, one of 4,097 is plain
// text (boundary vectors in the shared file). The writer's longest header is
// an attachment block with a long file name.
const maxEnvelopeHeaderBytes = 4096

const (
	envelopeTag         = "untrusted"
	attachmentTagPrefix = "untrusted-attachment-"
	attachmentDigestLen = 16
)

// SegmentKind tells plain text from an envelope.
type SegmentKind string

const (
	// SegmentText is text outside any envelope.
	SegmentText SegmentKind = "text"
	// SegmentEnvelope is one envelope: its markers, header and content.
	SegmentEnvelope SegmentKind = "envelope"
)

// EnvelopeForm is the marker form of an envelope.
type EnvelopeForm string

const (
	// FormUntrusted is `<untrusted ...>` ... `</untrusted>`.
	FormUntrusted EnvelopeForm = "untrusted"
	// FormAttachment is the digest-delimited attachment block.
	FormAttachment EnvelopeForm = "attachment"
)

// EnvelopeHeader holds the known header fields. An absent field is empty;
// AuthorIsActor is true only for the literal value `true`.
type EnvelopeHeader struct {
	Source        string
	From          string
	Kind          string
	Provenance    string
	Record        string
	AuthorIsActor bool
	Step          string
}

// Segment is one piece of a part. Start and End are byte offsets of the
// whole segment (markers included); InnerStart and InnerEnd are the offsets
// of an envelope's content, without the line feed after the opening marker
// and before the closing marker.
type Segment struct {
	Kind         SegmentKind
	Start        int
	End          int
	Form         EnvelopeForm
	Tag          string
	Header       EnvelopeHeader
	InnerStart   int
	InnerEnd     int
	Unterminated bool
}

// Parsed is the result of ParseEnvelopes.
type Parsed struct {
	Segments []Segment
	// Capped is set when the part held more than MaxEnvelopesPerPart
	// envelopes: the rest of the part is one text segment.
	Capped bool
}

// Envelopes counts the envelope segments.
func (p Parsed) Envelopes() int {
	n := 0
	for _, segment := range p.Segments {
		if segment.Kind == SegmentEnvelope {
			n++
		}
	}
	return n
}

// ParseEnvelopes splits one text part into plain-text and envelope segments,
// in order. The segments cover the part without gaps.
func ParseEnvelopes(part string) Parsed {
	var parsed Parsed
	envelopes := 0
	textStart := 0
	flushText := func(end int) {
		if end > textStart {
			parsed.Segments = append(parsed.Segments, Segment{Kind: SegmentText, Start: textStart, End: end})
		}
	}
	cursor := 0
	for cursor < len(part) {
		offset := strings.IndexByte(part[cursor:], '<')
		if offset < 0 {
			break
		}
		start := cursor + offset
		opening, ok := parseOpening(part, start)
		if !ok {
			cursor = start + 1
			continue
		}
		if envelopes == MaxEnvelopesPerPart {
			parsed.Capped = true
			break
		}
		flushText(start)
		segment := closeEnvelope(part, start, opening)
		parsed.Segments = append(parsed.Segments, segment)
		envelopes++
		cursor = segment.End
		textStart = segment.End
	}
	flushText(len(part))
	return parsed
}

// opening is a parsed opening marker.
type opening struct {
	form   EnvelopeForm
	tag    string
	header EnvelopeHeader
	end    int // offset just after '>'
}

// parseOpening reads an exact opening marker at part[start] == '<'.
func parseOpening(part string, start int) (opening, bool) {
	rest := part[start+1:]
	if !strings.HasPrefix(rest, envelopeTag) {
		return opening{}, false
	}
	var result opening
	position := start + 1
	switch {
	case strings.HasPrefix(rest, attachmentTagPrefix):
		tagEnd := position + len(attachmentTagPrefix) + attachmentDigestLen
		if tagEnd > len(part) || !isLowerHex(part[position+len(attachmentTagPrefix):tagEnd]) {
			return opening{}, false
		}
		result.form, result.tag = FormAttachment, part[position:tagEnd]
		position = tagEnd
	default:
		result.form, result.tag = FormUntrusted, envelopeTag
		position += len(envelopeTag)
	}
	header, end, ok := parseAttributes(part, start, position)
	if !ok {
		return opening{}, false
	}
	if result.form == FormUntrusted && header.Source == "" {
		return opening{}, false
	}
	result.header, result.end = header, end
	return result, true
}

// parseAttributes reads ` name="value"` pairs up to `>`. Every byte it reads
// is before the next '<' (a value cannot hold one), which keeps the parser
// linear.
func parseAttributes(part string, start, position int) (EnvelopeHeader, int, bool) {
	var header EnvelopeHeader
	var seen uint8
	for {
		// position+1-start is the marker length if part[position] is its '>'.
		if position >= len(part) || position+1-start > maxEnvelopeHeaderBytes {
			return EnvelopeHeader{}, 0, false
		}
		switch part[position] {
		case '>':
			return header, position + 1, true
		case ' ':
		default:
			return EnvelopeHeader{}, 0, false
		}
		position++
		nameStart := position
		for position < len(part) && isNameByte(part[position], position == nameStart) {
			position++
		}
		if position == nameStart || position+1 >= len(part) || part[position] != '=' || part[position+1] != '"' {
			return EnvelopeHeader{}, 0, false
		}
		name := part[nameStart:position]
		position += 2
		valueStart := position
		for position < len(part) && isValueByte(part[position]) {
			position++
		}
		if position >= len(part) || part[position] != '"' {
			return EnvelopeHeader{}, 0, false
		}
		bit := header.set(name, part[valueStart:position])
		if seen&bit != 0 {
			// A known field twice is not the writer's form.
			return EnvelopeHeader{}, 0, false
		}
		seen |= bit
		position++
	}
}

// set records a known field and returns its bit; an unknown field is
// ignored (bit 0).
func (h *EnvelopeHeader) set(name, value string) uint8 {
	switch name {
	case "source":
		h.Source = value
		return 1 << 0
	case "from":
		h.From = value
		return 1 << 1
	case "kind":
		h.Kind = value
		return 1 << 2
	case "provenance":
		h.Provenance = value
		return 1 << 3
	case "record":
		h.Record = value
		return 1 << 4
	case "author_is_actor":
		h.AuthorIsActor = value == "true"
		return 1 << 5
	case "step":
		h.Step = value
		return 1 << 6
	}
	return 0
}

// closeEnvelope finds the closing marker of an envelope that opens at start.
func closeEnvelope(part string, start int, open opening) Segment {
	segment := Segment{
		Kind:   SegmentEnvelope,
		Start:  start,
		Form:   open.form,
		Tag:    open.tag,
		Header: open.header,
	}
	innerStart := open.end
	if innerStart < len(part) && part[innerStart] == '\n' {
		innerStart++
	}
	segment.InnerStart = innerStart
	closing := "</" + open.tag + ">"
	offset := strings.Index(part[innerStart:], closing)
	if offset < 0 {
		segment.InnerEnd, segment.End, segment.Unterminated = len(part), len(part), true
		return segment
	}
	closeAt := innerStart + offset
	segment.End = closeAt + len(closing)
	segment.InnerEnd = closeAt
	if closeAt > innerStart && part[closeAt-1] == '\n' {
		segment.InnerEnd = closeAt - 1
	}
	return segment
}

func isLowerHex(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isNameByte(c byte, first bool) bool {
	if 'a' <= c && c <= 'z' {
		return true
	}
	return !first && (('0' <= c && c <= '9') || c == '_' || c == '-')
}

func isValueByte(c byte) bool {
	return c != '"' && c != '<' && c != '>' && c != '\n' && c != '\r'
}
