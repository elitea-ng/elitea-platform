package main

import "testing"

func TestBreakGlassPostureSourcesReadTheSealedRange(t *testing.T) {
	unset := breakGlassPostureSources(func(string) string { return "" }, true)
	if unset.SealedSourceRangeConfigured {
		t.Fatal("no sealed source range is set, but the posture reads one")
	}
	if !unset.TrustedProxyCIDRsConfigured {
		t.Fatalf("the trusted proxy fact is not carried through: %+v", unset)
	}
	set := breakGlassPostureSources(func(key string) string {
		if key == sealedSourceCIDRsEnv {
			return "10.0.0.0/8"
		}
		return ""
	}, false)
	if !set.SealedSourceRangeConfigured || set.TrustedProxyCIDRsConfigured {
		t.Fatalf("the sealed source range is set, but the posture does not read it: %+v", set)
	}
}
