package plans

// LevelFor is the confirmation a plan of this one step asks for, and whether
// the step is console only: the same computation Create makes for a stored plan
// (the highest danger of the step's entries, raised by the access and
// outside-endpoint rule). The tool declarations and their CI tests ask it, so a
// declared level can never be checked against a second implementation.
func LevelFor(step StepSpec) (level Level, consoleOnly bool) {
	return levelOf([]StepInfo{stepInfo(0, step)})
}
