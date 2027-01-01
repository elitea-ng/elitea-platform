package chatdiscovery

// ChildCostMicrosPerTurn is the cost all started agents and pipelines of a
// turn may have, in millionths of one currency unit: 5 units. It is no setting,
// because the worker is not told the cost of a model call yet.
const ChildCostMicrosPerTurn = 5_000_000

// Limits is what a chat may use of Auto-discovery in the modes after legacy.
type Limits struct {
	LaunchesPerTurn         int
	LaunchesPerConversation int
	SearchesPerTurn         int
	DescribesPerTurn        int
	ChildTokensPerTurn      int
}

// LimitField is one limit as a setting of the installation.
type LimitField struct {
	Key               string
	Default, Min, Max int
	// Of is the limit's place in Limits.
	Of func(*Limits) *int
}

// LimitFields is every limit that is a setting, in the order of the page.
var LimitFields = []LimitField{
	{"launches_per_turn", 3, 1, 12, func(l *Limits) *int { return &l.LaunchesPerTurn }},
	{"launches_per_conversation", 12, 1, 200, func(l *Limits) *int { return &l.LaunchesPerConversation }},
	{"searches_per_turn", 4, 1, 20, func(l *Limits) *int { return &l.SearchesPerTurn }},
	{"describes_per_turn", 6, 1, 20, func(l *Limits) *int { return &l.DescribesPerTurn }},
	{"child_tokens_per_turn", 300_000, 10_000, 1_000_000, func(l *Limits) *int { return &l.ChildTokensPerTurn }},
}

// DefaultLimits is the limits of an installation that set none.
func DefaultLimits() Limits {
	var limits Limits
	for _, field := range LimitFields {
		*field.Of(&limits) = field.Default
	}
	return limits
}
