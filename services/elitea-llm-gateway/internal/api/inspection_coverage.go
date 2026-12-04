package api

// inspection_coverage.go: what the guardrail pipeline inspects, stated in
// code (ADR-0058 decision 3 "Coverage, stated", story E1.13, issue 2354).
//
// Every route of the router is in exactly one of InspectedRoutes and
// UninspectedRoutes; inspection_coverage_test.go walks the real router and
// fails on a route in neither (or in both). A new route is added to one of
// the lists in the same change, with a reason when it is not inspected.
// The documentation page admin/enterprise-controls/content-controls.mdx
// ("What the gateway does not inspect") lists every uninspected route and
// part with its reason word for word. inspection_coverage_test.go holds the
// lists equal to testdata/inspection_coverage.json (regenerate with
// go test ./internal/api/ -run TestCoverageFile -update), and the docs test
// apps/elitea-docs/scripts/inspection-coverage.test.mjs reads that file and
// fails when the page misses one.

// CoverageRoute is one route of the router and, when it is not inspected,
// why.
type CoverageRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Reason  string `json:"reason,omitempty"`
}

// CoveragePart is one kind of request part the pipeline does not inspect on
// an inspected route.
type CoveragePart struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

// InspectedRoutes are the routes whose text parts the guardrail pipeline
// inspects: the input stage on the request text, and on chat, text,
// responses and messages answers the output stage. A provider's own filter
// result on these routes is the signal content.provider_refusal.
var InspectedRoutes = []CoverageRoute{
	{Method: "POST", Pattern: "/llm/v1/chat/completions"},
	{Method: "POST", Pattern: "/llm/v1/completions"},
	{Method: "POST", Pattern: "/llm/v1/responses"},
	{Method: "POST", Pattern: "/llm/v1/messages"},
	{Method: "POST", Pattern: "/llm/v1/embeddings"},
}

// UninspectedRoutes are the routes the guardrail pipeline does not inspect,
// each with the reason the documentation states.
var UninspectedRoutes = []CoverageRoute{
	{Method: "POST", Pattern: "/llm/v1/images/generations", Reason: "Image generation is not inspected: a non-goal of ADR-0058."},
	{Method: "POST", Pattern: "/llm/v1/images/edits", Reason: "Image edits are not inspected: a non-goal of ADR-0058."},
	{Method: "POST", Pattern: "/llm/v1/images/variations", Reason: "Image variations are not inspected: a non-goal of ADR-0058."},
	{Method: "POST", Pattern: "/llm/v1/audio/speech", Reason: "Audio is not inspected: a non-goal of ADR-0058; a later ADR may add transcripts as an input."},
	{Method: "POST", Pattern: "/llm/v1/audio/transcriptions", Reason: "Audio is not inspected: a non-goal of ADR-0058; a later ADR may add transcripts as an input."},
	{Method: "POST", Pattern: "/llm/v1/audio/translations", Reason: "Audio is not inspected: a non-goal of ADR-0058; a later ADR may add transcripts as an input."},
	{Method: "GET", Pattern: "/llm/v1/realtime", Reason: "Realtime sessions are not inspected: a non-goal of ADR-0058; a later ADR may add transcripts as an input."},
	{Method: "POST", Pattern: "/llm/v1/messages/count_tokens", Reason: "Counts tokens only: the provider returns a number, never model text."},
	{Method: "POST", Pattern: "/llm/v1/messages/*", Reason: "Not a model call: any other messages sub-path is answered 404."},
	{Method: "GET", Pattern: "/llm/v1/models", Reason: "Not a model call: lists the models a project may use."},
	{Method: "GET", Pattern: "/llm/v1/models/*", Reason: "Not a model call: describes one model."},
	{Method: "POST", Pattern: "/llm/v1/check_connection", Reason: "Not a model call on behalf of a person: tests an administrator's provider credential."},
	{Method: "POST", Pattern: "/llm/v1/list_provider_models", Reason: "Not a model call: lists a provider's models for an administrator."},
	{Method: "POST", Pattern: "/llm/v1/list_provider_voices", Reason: "Not a model call: lists a provider's voices for an administrator."},
	{Method: "POST", Pattern: "/llm/v1/metered/admit", Reason: "Not a model call: admits a metered tool operation against the budget."},
	{Method: "POST", Pattern: "/llm/v1/metered/settle", Reason: "Not a model call: bills a metered tool operation."},
}

// UninspectedParts are the parts of a request on an inspected route that
// the guardrail pipeline does not inspect.
var UninspectedParts = []CoveragePart{
	{Part: "Image blocks", Reason: "Image and file blocks of a request are not inspected: a non-goal of ADR-0058."},
	{Part: "File blocks", Reason: "Image and file blocks of a request are not inspected: a non-goal of ADR-0058."},
}
