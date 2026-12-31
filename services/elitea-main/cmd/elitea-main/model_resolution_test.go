package main

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Until the gateway client is bound, and on an install with no gateway, the
// source says nothing about any row and does not fail the catalogue.
func TestModelResolutionSourceIsSilentWithoutAGateway(t *testing.T) {
	source := &modelResolutionSource{}
	rows := []objectids.ConfigurationID{objectids.ConfigurationIDFromTestNumber(1)}
	got, err := source.ModelRowResolution(t.Context(), objectids.ProjectIDFromTestNumber(7), rows)
	if err != nil || got != nil {
		t.Fatalf("answer = %v, %v; want nil and no error", got, err)
	}
	source.bind(nil)
	got, err = source.ModelRowResolution(t.Context(), objectids.ProjectIDFromTestNumber(7), rows)
	if err != nil || got != nil {
		t.Fatalf("answer after a nil bind = %v, %v; want nil and no error", got, err)
	}
}
