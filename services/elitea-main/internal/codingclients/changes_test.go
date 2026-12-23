package codingclients_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

var governedBoot = codingclients.Boot{Issuer: codingmeta.IssuerNative, GovernedConfigured: true}

func TestWidenings(t *testing.T) {
	prior := platformconfig.Values{
		codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelSessionDays: 10.0, codingclients.KeyConsentMaxAge: 60.0,
	}
	for name, tc := range map[string]struct {
		saved map[string]any
		want  []string
	}{
		"a switch on":                {map[string]any{codingclients.KeyModelEnabled: true}, []string{codingclients.KeyModelEnabled}},
		"a switch kept on":           {map[string]any{codingclients.KeyProjectMCPEnabled: true}, nil},
		"a switch off":               {map[string]any{codingclients.KeyProjectMCPEnabled: false}, nil},
		"registration on":            {map[string]any{codingclients.KeyDynamicRegistration: true}, []string{codingclients.KeyDynamicRegistration}},
		"the issuer changed":         {map[string]any{codingclients.KeyProjectMCPIssuer: "governed_inbound"}, []string{codingclients.KeyProjectMCPIssuer}},
		"the issuer kept":            {map[string]any{codingclients.KeyProjectMCPIssuer: "native"}, nil},
		"a cap raised":               {map[string]any{codingclients.KeyModelSessionDays: 20.0}, []string{codingclients.KeyModelIdleDays, codingclients.KeyModelSessionDays}},
		"a cap lowered":              {map[string]any{codingclients.KeyModelSessionDays: 5.0}, nil},
		"the consent window raised":  {map[string]any{codingclients.KeyConsentMaxAge: 120.0}, []string{codingclients.KeyConsentMaxAge}},
		"the consent window lowered": {map[string]any{codingclients.KeyConsentMaxAge: 30.0}, nil},
		"the default cap raised":     {map[string]any{codingclients.KeyProjectMCPSessionDays: 60.0}, []string{codingclients.KeyProjectMCPSessionDays}},
	} {
		got := codingclients.WideningOfSave(prior, tc.saved, governedBoot).Keys
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: widened %v, want %v", name, got, tc.want)
		}
	}
}

func TestNarrowingAndOpening(t *testing.T) {
	both := platformconfig.Values{codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelEnabled: true}
	cases := []struct {
		name         string
		prior        platformconfig.Values
		saved        map[string]any
		narrow, open []nativeauth.ResourceKind
	}{
		{"the project switch off", both, map[string]any{codingclients.KeyProjectMCPEnabled: false},
			[]nativeauth.ResourceKind{nativeauth.ResourceProjectMCP}, nil},
		{"the model switch off", both, map[string]any{codingclients.KeyModelEnabled: false},
			[]nativeauth.ResourceKind{nativeauth.ResourceModel}, nil},
		{"the issuer to governed closes the project server", both, map[string]any{codingclients.KeyProjectMCPIssuer: "governed_inbound"},
			[]nativeauth.ResourceKind{nativeauth.ResourceProjectMCP}, nil},
		{"a lifetime changes nothing open", both, map[string]any{codingclients.KeyModelSessionDays: 3.0}, nil, nil},
		{"both on", nil, map[string]any{codingclients.KeyProjectMCPEnabled: true, codingclients.KeyModelEnabled: true},
			nil, []nativeauth.ResourceKind{nativeauth.ResourceProjectMCP, nativeauth.ResourceModel}},
		{"switching on what is off while the issuer is governed opens nothing",
			platformconfig.Values{codingclients.KeyProjectMCPIssuer: "governed_inbound"},
			map[string]any{codingclients.KeyProjectMCPEnabled: true}, nil, nil},
	}
	for _, tc := range cases {
		if got := codingclients.NarrowingOfSave(tc.prior, tc.saved, governedBoot).Kinds(); !slices.Equal(got, tc.narrow) {
			t.Errorf("%s: closes %v, want %v", tc.name, got, tc.narrow)
		}
		if got := codingclients.OpeningOfSave(tc.prior, tc.saved, governedBoot).Kinds(); !slices.Equal(got, tc.open) {
			t.Errorf("%s: opens %v, want %v", tc.name, got, tc.open)
		}
	}
}

func TestValidateSave(t *testing.T) {
	for name, tc := range map[string]struct {
		prior   platformconfig.Values
		saved   map[string]any
		boot    codingclients.Boot
		refused string
	}{
		"a lifetime above 90 days":        {nil, map[string]any{codingclients.KeyProjectMCPSessionDays: 91.0}, governedBoot, "90"},
		"an idle time above 90 days":      {nil, map[string]any{codingclients.KeyModelIdleDays: 91.0}, governedBoot, "90"},
		"a fractional lifetime":           {nil, map[string]any{codingclients.KeyModelIdleDays: 1.5}, governedBoot, "whole number"},
		"zero days":                       {nil, map[string]any{codingclients.KeyModelIdleDays: 0.0}, governedBoot, "whole number"},
		"a consent window under 15 min":   {nil, map[string]any{codingclients.KeyConsentMaxAge: 14.0}, governedBoot, "15"},
		"a consent window above 24 hours": {nil, map[string]any{codingclients.KeyConsentMaxAge: 1441.0}, governedBoot, "1440"},
		"idle above the cap saved":        {nil, map[string]any{codingclients.KeyModelIdleDays: 40.0, codingclients.KeyModelSessionDays: 30.0}, governedBoot, "longer"},
		"idle raised above the stored cap": {platformconfig.Values{codingclients.KeyModelSessionDays: 10.0},
			map[string]any{codingclients.KeyModelIdleDays: 11.0}, governedBoot, "longer"},
		"the cap lowered under the stored idle time": {platformconfig.Values{codingclients.KeyProjectMCPIdleDays: 20.0, codingclients.KeyProjectMCPSessionDays: 40.0},
			map[string]any{codingclients.KeyProjectMCPSessionDays: 10.0}, governedBoot, "longer"},
		"an unknown issuer": {nil, map[string]any{codingclients.KeyProjectMCPIssuer: "other"}, governedBoot, "must be"},
		"governed without an issuer configured": {nil, map[string]any{codingclients.KeyProjectMCPIssuer: "governed_inbound"},
			codingclients.Boot{}, "no governed inbound issuer"},
		"fine": {nil, map[string]any{codingclients.KeyModelIdleDays: 30.0, codingclients.KeyModelSessionDays: 30.0, codingclients.KeyConsentMaxAge: 15.0, codingclients.KeyProjectMCPSessionDays: 90.0}, governedBoot, ""},
		"a cap alone shorter than the default idle time": {nil, map[string]any{codingclients.KeyModelSessionDays: 7.0}, governedBoot, ""},
	} {
		got := codingclients.ValidateSave(tc.prior, tc.saved, tc.boot)
		if tc.refused == "" && got != "" || tc.refused != "" && !strings.Contains(got, tc.refused) {
			t.Errorf("%s: %q, want a refusal containing %q", name, got, tc.refused)
		}
	}
}

func TestEveryLifetimeLimitCeilingIsNinetyDays(t *testing.T) {
	for _, l := range codingclients.Limits {
		if l.Unit == "days" && l.Ceiling != 90 {
			t.Errorf("%s ceiling %d", l.Key, l.Ceiling)
		}
	}
}
