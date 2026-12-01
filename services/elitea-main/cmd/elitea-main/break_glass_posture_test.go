package main

import "testing"

func TestBreakGlassPostureSourcesReadTheSealedRange(t *testing.T) {
	unset := breakGlassPostureSources(func(string) string { return "" }, true, false, true)
	if unset.SealedSourceRangeConfigured {
		t.Fatal("no sealed source range is set, but the posture reads one")
	}
	if !unset.SingleSignOnFromEnvironment || unset.FormSignInEnabled || !unset.TrustedProxyCIDRsConfigured {
		t.Fatalf("sign-in and proxy facts not carried through: %+v", unset)
	}
	set := breakGlassPostureSources(func(key string) string {
		if key == sealedSourceCIDRsEnv {
			return "10.0.0.0/8"
		}
		return ""
	}, false, true, false)
	if !set.SealedSourceRangeConfigured {
		t.Fatal("the sealed source range is set, but the posture does not read it")
	}
}
