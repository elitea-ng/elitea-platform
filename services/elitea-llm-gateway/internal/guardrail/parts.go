package guardrail

// parts.go — the kind of each part of an input stage (ADR-0058 decision 3,
// E1.6a #2347).
//
// A finding means something different depending on who wrote the text: the
// same string is an attack on the reader when it sits in another person's
// attachment and an attempt by the caller when it is typed. The gateway can
// only tell the two apart on a request that a TRUSTED assembler built (the
// worker or a first-party engine; llmproxy.AssemblerFromContext), so only
// such a request is split by origin:
//
//   - A tool-role part is a PartToolResult.
//   - Each untrusted envelope inside any other text (envelope.go) is its own
//     part of kind PartEnvelope: the opening marker (Part.Marker; its header
//     values come from the stored record, for example an attachment name)
//     and the inner text, both with the parsed header. The closing marker
//     and the line feeds around the inner text are kept as they are and
//     are not scanned.
//   - The text outside every envelope stays PartUserTurn.
//
// On every other request (a v1/v2 identity, an empty assembler, a client
// that assembles its own requests) nothing is honoured: each text is one
// PartUserTurn part, its envelope-shaped text included, and Part.Claimed
// records the kind the client claimed for it: tool_result for a tool-role
// part, envelope for a text that holds an envelope, user_turn otherwise.
// A claim of tool_result or envelope becomes the verdict label
// `claimed_part:<kind>` of the parts that hold a finding (pipeline.go); a
// user_turn claim is no label. It never changes the type or the
// disposition of the verdict.
//
// Offsets: a finding's byte range is relative to the part that was scanned.
// For an envelope part that is the inner text, which the worker writes from
// the stored content with only its envelope delimiters neutralised (a locator
// with a step is in those neutralised coordinates; signal.go). The part list keeps the order of the texts,
// and inside a text the order of its segments (the excerpt story E7.2 relies
// on it).

import (
	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// PartKind is the origin of one part of the input stage.
type PartKind string

const (
	// PartUserTurn is the caller's own text: every part of a request that is
	// not trusted, and the text outside every envelope of a trusted one.
	PartUserTurn PartKind = "user_turn"
	// PartToolResult is a tool-role part of a trusted request.
	PartToolResult PartKind = "tool_result"
	// PartEnvelope is one untrusted envelope of a trusted request.
	PartEnvelope PartKind = "envelope"
)

// ClaimedPartLabel is the verdict label of a part kind that a client claimed
// on a request that is not trusted.
func ClaimedPartLabel(kind PartKind) string {
	return guardrailoutcome.LabelClaimedPartPrefix + string(kind)
}

// Part is one text the input stage scans.
type Part struct {
	Text string
	// Kind is the kind the gateway honours: always PartUserTurn on a request
	// that is not trusted.
	Kind PartKind
	// Claimed is the kind the client claimed, set only on a request that is
	// not trusted; empty on a trusted one.
	Claimed PartKind
	// Attested marks every part of a request a registered desktop signed
	// (SplitInputAttested, ADR-0058 E9.11b): honoured like a trusted
	// request's, typed with the origin client_attested.
	Attested bool
	// ToolName is the tool that returned a tool_result part of an attested
	// request, as the request names it: the desktop's claim, recorded in the
	// provenance as claimed.
	ToolName string
	// Header is the parsed envelope header of a PartEnvelope part.
	Header *EnvelopeHeader
	// Marker is set on the part that holds an envelope's opening marker.
	Marker bool
	// Form is the marker form of a PartEnvelope part.
	Form EnvelopeForm
	// untrusted is the untrusted text the keyed digest of a finding in this
	// part covers (ADR-0058 E1.6b): the inner text of an envelope (also for
	// the part of its opening marker), the inner text of the one envelope of
	// a tool result, else the whole tool result. Empty on a user_turn part.
	untrusted string
	// innerStart and innerEnd are the byte range of the envelope's inner
	// text in Text, set (hasInner) on the inner part of an envelope (the
	// whole part) and on a tool result wrapped in one envelope: what a
	// locator's step range is relative to (signal.go).
	innerStart, innerEnd int
	hasInner             bool
}

// InUntrustedScope reports whether a detector with content `untrusted` or
// `tool_results` reads the part: on a trusted request a tool result or an
// envelope part, on any other request a part that the client sent as a tool
// result (the meaning `tool_results` has always had).
func (p Part) InUntrustedScope() bool {
	return p.Kind == PartToolResult || p.Kind == PartEnvelope || p.Claimed == PartToolResult
}

// viewClass is the class of parts a detector view may hold together. On a
// trusted request it is the kind. On any other request every part is a
// user_turn, and the tool-role parts are still kept apart from the rest, as
// they always were (an adapter reads them as documents).
func (p Part) viewClass() PartKind {
	if p.Claimed == PartToolResult {
		return PartToolResult
	}
	if p.Kind == "" {
		return PartUserTurn
	}
	return p.Kind
}

// kind is the honoured kind, PartUserTurn when unset.
func (p Part) kind() PartKind {
	if p.Kind == "" {
		return PartUserTurn
	}
	return p.Kind
}

// piece is one piece of an input text: the index of a part, or a literal
// that is kept as it is (part < 0).
type piece struct {
	part    int
	literal string
}

// InputParts is the part list of an input stage and how to put the masked
// parts back into the texts they came from.
type InputParts struct {
	Parts  []Part
	pieces [][]piece
}

// SplitInput classifies texts into parts. tool marks the tool-role texts.
// trusted is the trust decision of the request's verified assembler.
func SplitInput(texts []string, tool []bool, trusted bool) InputParts {
	in := InputParts{pieces: make([][]piece, len(texts))}
	for i, text := range texts {
		isTool := i < len(tool) && tool[i]
		switch {
		case !trusted:
			in.add(i, Part{Text: text, Kind: PartUserTurn, Claimed: claimedKind(text, isTool)})
		case isTool:
			in.add(i, toolResultPart(text))
		default:
			in.splitEnvelopes(i, text)
		}
	}
	return in
}

// SplitInputAttested classifies the texts of a request a registered desktop
// signed (ADR-0058 E9.11b) by the kind the desktop signed for the message
// of each text (kinds): a tool-role text signed tool_result is a tool
// result, a text of any other role signed envelope has its envelopes
// honoured, and every other text (signed user_turn, unsigned, or a kind
// that does not fit its role) is the caller's own turn, its envelope-shaped
// text included. Every part is marked Attested, so a finding in an
// untrusted part is typed with the origin client_attested and never
// server. names, when set, names the tool of each tool-role text (empty:
// none).
func SplitInputAttested(texts []string, tool []bool, kinds []PartKind, names []string) InputParts {
	in := InputParts{pieces: make([][]piece, len(texts))}
	for i, text := range texts {
		isTool := i < len(tool) && tool[i]
		var kind PartKind
		if i < len(kinds) {
			kind = kinds[i]
		}
		switch {
		case kind == PartToolResult && isTool:
			in.add(i, toolResultPart(text))
		case kind == PartEnvelope && !isTool:
			in.splitEnvelopes(i, text)
		default:
			in.add(i, Part{Text: text, Kind: PartUserTurn})
		}
	}
	for i := range in.Parts {
		in.Parts[i].Attested = true
	}
	for text, pieces := range in.pieces {
		if text >= len(names) || names[text] == "" || text >= len(tool) || !tool[text] {
			continue
		}
		for _, pc := range pieces {
			if pc.part >= 0 && in.Parts[pc.part].Kind == PartToolResult {
				in.Parts[pc.part].ToolName = names[text]
			}
		}
	}
	return in
}

// toolResultPart is the part of one tool result of a trusted request. A
// tool result the worker wrapped in one envelope keeps that envelope's
// header (its provenance) and digests the envelope's inner text, so that the
// same output gives the same digest whatever the step reference.
func toolResultPart(text string) Part {
	part := Part{Text: text, Kind: PartToolResult, untrusted: text}
	parsed := ParseEnvelopes(text)
	if parsed.Envelopes() != 1 {
		return part
	}
	for _, segment := range parsed.Segments {
		if segment.Kind != SegmentEnvelope {
			continue
		}
		header := segment.Header
		part.Header, part.Form = &header, segment.Form
		part.innerStart, part.innerEnd, part.hasInner = segment.InnerStart, segment.InnerEnd, true
		if inner := text[segment.InnerStart:segment.InnerEnd]; inner != "" {
			part.untrusted = inner
		}
	}
	return part
}

// claimedKind is the kind a client claims for one text of a request that is
// not trusted.
func claimedKind(text string, tool bool) PartKind {
	switch {
	case tool:
		return PartToolResult
	case ParseEnvelopes(text).Envelopes() > 0:
		return PartEnvelope
	}
	return PartUserTurn
}

func (in *InputParts) add(text int, part Part) {
	in.pieces[text] = append(in.pieces[text], piece{part: len(in.Parts)})
	in.Parts = append(in.Parts, part)
}

func (in *InputParts) keep(text int, literal string) {
	if literal != "" {
		in.pieces[text] = append(in.pieces[text], piece{part: -1, literal: literal})
	}
}

// addText adds a non-empty part, or keeps an empty one as a literal.
func (in *InputParts) addText(text int, part Part) {
	if part.Text == "" {
		return
	}
	in.add(text, part)
}

// splitEnvelopes splits one text of a trusted request into user_turn and
// envelope parts.
func (in *InputParts) splitEnvelopes(text int, value string) {
	parsed := ParseEnvelopes(value)
	if parsed.Envelopes() == 0 {
		in.add(text, Part{Text: value, Kind: PartUserTurn})
		return
	}
	for _, segment := range parsed.Segments {
		if segment.Kind == SegmentText {
			in.addText(text, Part{Text: value[segment.Start:segment.End], Kind: PartUserTurn})
			continue
		}
		header := segment.Header
		markerEnd := segment.InnerStart
		if markerEnd > segment.Start && value[markerEnd-1] == '\n' {
			markerEnd--
		}
		inner := value[segment.InnerStart:segment.InnerEnd]
		in.add(text, Part{Text: value[segment.Start:markerEnd], Kind: PartEnvelope, Header: &header, Marker: true, Form: segment.Form, untrusted: inner})
		in.keep(text, value[markerEnd:segment.InnerStart])
		if inner == "" {
			in.keep(text, value[segment.InnerStart:segment.End])
			continue
		}
		in.add(text, Part{Text: inner, Kind: PartEnvelope, Header: &header, Form: segment.Form, untrusted: inner, innerEnd: len(inner), hasInner: true})
		in.keep(text, value[segment.InnerEnd:segment.End])
	}
}

// Texts returns the text of every part, in part order.
func (in InputParts) Texts() []string {
	out := make([]string, len(in.Parts))
	for i, part := range in.Parts {
		out[i] = part.Text
	}
	return out
}

// Join puts masked part texts (in part order) back into the input texts.
// The literal pieces are kept as they are.
func (in InputParts) Join(masked []string) []string {
	out := make([]string, len(in.pieces))
	for i, pieces := range in.pieces {
		if len(pieces) == 1 && pieces[0].part >= 0 {
			out[i] = masked[pieces[0].part]
			continue
		}
		size := 0
		for _, pc := range pieces {
			if pc.part >= 0 {
				size += len(masked[pc.part])
			} else {
				size += len(pc.literal)
			}
		}
		b := make([]byte, 0, size)
		for _, pc := range pieces {
			if pc.part >= 0 {
				b = append(b, masked[pc.part]...)
			} else {
				b = append(b, pc.literal...)
			}
		}
		out[i] = string(b)
	}
	return out
}
