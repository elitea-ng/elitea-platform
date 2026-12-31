package output

import (
	"encoding/json"
	"sync"
)

// NodeEventEnvelope is what the stages that look at a node event frame's type
// read of its browser data: the frame decoded once, however many stages ask
// (ADR-0074, issue 4842). Its fields and their tags are the ones those stages
// each declared for themselves, so a frame decodes, or fails to decode, as it
// did for each of them.
type NodeEventEnvelope struct {
	Type                string                     `json:"type"`
	StreamID            string                     `json:"stream_id"`
	MessageID           string                     `json:"message_id"`
	ExecutionGeneration string                     `json:"execution_generation"`
	SIOEvent            string                     `json:"sio_event"`
	ResponseMetadata    map[string]json.RawMessage `json:"response_metadata"`
}

// envelopeCell holds the decode of one frame's browser data, made at most once.
type envelopeCell struct {
	once  sync.Once
	value NodeEventEnvelope
	err   error
}

// WithEnvelope returns the frame with a place for its envelope, so every copy
// of the result shares one decode. A frame that already has one is returned as
// it is.
func (f NodeEventFrame) WithEnvelope() NodeEventFrame {
	if f.envelope == nil {
		f.envelope = new(envelopeCell)
	}
	return f
}

// Envelope decodes the frame's browser data into its envelope. With a place
// for it (WithEnvelope, which IngestNodeEvent gives every frame) the decode
// happens once for all copies of the frame; without one it happens on every
// call. The returned map is shared: callers read it and never change it.
func (f NodeEventFrame) Envelope() (NodeEventEnvelope, error) {
	if f.envelope == nil {
		return decodeEnvelope(f.BrowserData)
	}
	f.envelope.once.Do(func() { f.envelope.value, f.envelope.err = decodeEnvelope(f.BrowserData) })
	return f.envelope.value, f.envelope.err
}

func decodeEnvelope(data json.RawMessage) (NodeEventEnvelope, error) {
	var envelope NodeEventEnvelope
	err := json.Unmarshal(data, &envelope)
	return envelope, err
}
