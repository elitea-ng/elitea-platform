package keepready

// The input limit the agent page uses to say whether what is kept ready fits a
// model. It is the input limit the worker resolves for the default budget of
// an agent (balanced, automatic output): ModelContextLimitsV1 is frozen from
// the same three numbers of the model, and the Rust context budget resolves
// them the same way. testdata/input_limits.json is shared by both tests, so
// the two cannot drift apart.
const (
	balancedTotalTokens = 272_000
	autoOutputFloor     = 1_024
	minMarginTokens     = 1_024
	maxMarginTokens     = 8_192
)

// InputLimit is how many tokens of input a model with this context window,
// output limit and optional input ceiling can read under the default budget.
// The numbers are the model's, with the catalogue's defaults already applied
// when the model states none. It reports false when the model leaves no room
// for input, as the worker refuses to run it then.
func InputLimit(contextWindow, maxOutput int, maxInput *int) (int, bool) {
	if contextWindow <= 0 || maxOutput <= 0 || maxOutput >= contextWindow || (maxInput != nil && *maxInput <= 0) {
		return 0, false
	}
	total := min(balancedTotalTokens, contextWindow)
	margin := min(max(total/100, minMarginTokens), maxMarginTokens)
	limit := total - min(maxOutput, autoOutputFloor) - margin
	if limit <= 0 {
		return 0, false
	}
	if maxInput != nil {
		limit = min(limit, *maxInput)
	}
	return limit, true
}
