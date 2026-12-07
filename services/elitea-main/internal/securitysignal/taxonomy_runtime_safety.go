package securitysignal

// The registry rows of the runtime safety signals (ADR-0058 section 3,
// stories E3.7a #2377, E3.7b #2378 and E3.7c #2379; taxonomy 1.11.0).
//
// resource.suspended (decision 2: high) gains an end (disposition observed,
// info: a resume never pages anyone) and a closed severity attribute,
// source, the suspension's writer. A start is high for every source but the
// scheduled kill switch self-test, whose synthetic suspension starts and
// ends every day by design: its start is info. Only the self-test code path
// writes that source (safety.CreateRequest keeps it unexported, and the
// service refuses it for any target but the synthetic agent); a self-test
// that fails raises platform.kill_switch_selftest_failed at high instead.

// The resource.suspended severity attribute and its values (the suspension
// sources of internal/application/safety, mirrored here: this package sits
// below it; a test keeps them equal).
const (
	SourceAttribute = "source"

	SuspensionSourceManual        = "manual"
	SuspensionSourceBreaker       = "breaker"
	SuspensionSourceCertification = "certification"
	SuspensionSourceSelfTest      = "self_test"
	SuspensionSourceDismissal     = "dismissal"
)

// TypeSelfTestFailed is the kill switch self-test that failed: the
// synthetic agent was not refused within the stop SLO, was still refused
// after the resume, or its suspension could not be resumed or outlived a
// pass.
const TypeSelfTestFailed = "platform.kill_switch_selftest_failed"

// suspensionSources is the closed value set of the source attribute.
var suspensionSources = []string{
	SuspensionSourceManual, SuspensionSourceBreaker, SuspensionSourceCertification,
	SuspensionSourceSelfTest, SuspensionSourceDismissal,
}

// resourceSuspendedType is resource.suspended: a start (suspended) is high,
// info for the self-test; an end (observed) is info whatever the source.
//
// The start keeps its AnyValue row (taxonomy 1.10.0 had only that row), so
// an override stored before 1.11.0 as "resource.suspended:suspended=..."
// keeps its meaning: every start but the self-test's, which has its own
// row.
func resourceSuspendedType() Type {
	rows := []SeverityRow{
		{Disposition: suspended, Value: AnyValue, Severity: SeverityHigh},
		{Disposition: suspended, Value: SuspensionSourceSelfTest, Severity: SeverityInfo},
		{Disposition: observed, Value: AnyValue, Severity: SeverityInfo},
	}
	return Type{
		Name: "resource.suspended", Title: "Suspension started or ended",
		Dispositions: []Disposition{suspended, observed},
		Attribute:    &Attribute{Name: SourceAttribute, Values: suspensionSources},
		Severity:     rows,
		NoCoalesce:   true,
	}
}

// runtimeSafetyTypesV1 are the runtime safety types this file adds.
var runtimeSafetyTypesV1 = []Type{
	{
		Name: TypeSelfTestFailed, Title: "Kill switch self-test failed",
		Dispositions: []Disposition{observed}, Severity: uniform(SeverityHigh, observed), NoCoalesce: true,
	},
}
