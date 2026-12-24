package repos

// The start and continuation paths find these methods by a type assertion on
// the transaction (tx.(someQuerier)). A signature that drifts from the
// executor does not fail the build: the assertion turns false and the route
// is refused at run time. These guards make the build fail instead.
var (
	_ currentApplicationVersionQuerier        = pgxExecutor{}
	_ currentApplicationNestingQuerier        = pgxExecutor{}
	_ currentAgentTerminalWriter              = pgxExecutor{}
	_ localWorkThreadQuerier                  = pgxExecutor{}
	_ localChildConversationQuerier           = pgxExecutor{}
	_ handingOffFenceQuerier                  = pgxExecutor{}
	_ governedRefusalQuerier                  = pgxExecutor{}
	_ currentStaticContinuationQuerier        = pgxExecutor{}
	_ currentRegenerationQuerier              = pgxExecutor{}
	_ currentIndexTerminalNotificationQueries = pgxExecutor{}
	_ currentConversationSettlingQuerier      = pgxExecutor{}
	_ currentContinuationQuerier              = pgxExecutor{}
	_ currentApplicationStartQuerier          = pgxExecutor{}
	_ currentAgentTraceBindingQuerier         = pgxExecutor{}
	_ currentAgentTaskStatusQuerier           = pgxExecutor{}
	_ currentAgentCancelQuerier               = pgxExecutor{}
	_ currentAdhocStartQuerier                = pgxExecutor{}
	_ cloudRegenerationQuerier                = pgxExecutor{}
	_ agentExecutionTerminalNodeEventQuerier  = pgxExecutor{}
	_ orchestratorVersionDetailsQuerier       = pgxExecutor{}
)
