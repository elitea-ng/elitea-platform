package pipelinetriggers

// The address of a legacy inbound trigger (ADR-0069 decision 15, issue 4561).
//
//	/api/v2/pipeline_trigger/...
//
// After the GUID switch an old address ends. It is still registered, on the
// root mux where the inbound routes are, so that a sender that holds one gets
// an answer and the call never falls through to the web app. The answer is ONE
// fixed refusal. The handler does no lookup (it reads no table, not even the
// directory), reads no body, makes no audit row, and gives no hint: the status
// and the body are those of an unknown webhook on the hooks route, so an old
// address cannot be told from an address that never existed. A number, a GUID,
// a known token id and a wrong one all get the same answer.
//
// The one thing it does is raise the access signal when the request carried a
// credential, as every other refusal of the inbound routes does, so an operator
// can see that something still calls an address that has ended.

import "net/http"

// OldAddressPath is the pattern that holds every shape of an old address: the
// two registered before the switch, with or without a provider suffix, and
// anything below them. It is a wildcard on purpose: a shape that the router did
// not name would fall through to the web app.
const OldAddressPath = "/api/v2/pipeline_trigger/*"

// OldAddressRoot is the same address without the trailing segment.
const OldAddressRoot = "/api/v2/pipeline_trigger"

// OldAddress answers every call, with any method, to an old trigger address.
func (h *Handler) OldAddress(w http.ResponseWriter, r *http.Request) {
	signalRefusalPresented(r, SignalReasonTriggerUnknown)
	writeError(w, http.StatusUnauthorized, webhookRefusal)
}
