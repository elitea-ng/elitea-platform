package deepwiki

// WithoutCallbacksForTest is what WithoutModelCallbacks does to the rewriter
// the route builds (a governed run's facade instance).
func (rw *InvokeRewriter) WithoutCallbacksForTest() *InvokeRewriter {
	rw.noCallbacks = true
	return rw
}
