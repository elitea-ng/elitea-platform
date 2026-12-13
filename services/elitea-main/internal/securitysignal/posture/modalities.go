package posture

// UninspectedModalities are the kinds of model request the LLM gateway does
// not inspect (ADR-0058 decision 3 "Coverage, stated", E1.13, #2354). The
// gateway states its coverage in code
// (services/elitea-llm-gateway/internal/api/inspection_coverage.go) and in
// testdata/inspection_coverage.json beside it. The gateway is a separate
// module with no channel to Main for this, so Main holds the list here, and
// modalities_test.go reads that JSON file and fails when a non-goal route or
// part of the gateway has no modality here.
var UninspectedModalities = []Modality{
	{Name: "image_generation", Reason: "Image generation, edits and variations are not inspected: a non-goal of ADR-0058."},
	{Name: "audio", Reason: "Speech, transcription and translation are not inspected: a non-goal of ADR-0058."},
	{Name: "realtime", Reason: "Realtime sessions are not inspected: a non-goal of ADR-0058."},
	{Name: "image_blocks", Reason: "Image blocks of a request are not inspected: a non-goal of ADR-0058."},
	{Name: "file_blocks", Reason: "File blocks of a request are not inspected: a non-goal of ADR-0058."},
}
