package notify_test

// The detection-weakening kinds of a route change (ADR-0058 decision 8,
// E5.6d issue 2673): deleting, switching off or emptying a route is
// route_removed; a narrower filter, fewer recipients, a dropped channel or a
// lower cap is route_narrowed; a create, a rename and every widening is
// neither. And the floor check refuses unrouting a floor type.

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

func teamRoute() notify.Route {
	return notify.Route{
		ID: objectids.V4FromTestNumber[objectids.ObjectID](2), Name: "Security team", Enabled: true,
		MinSeverity: securitysignal.SeverityMedium, MinConfidence: securitysignal.ConfidenceMedium,
		Categories: []string{"access", "content"}, ProjectIDs: []objectids.ProjectID{},
		IncludeDerived: true,
		Recipients:     notify.Recipients{Kind: notify.RecipientUsers, UserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(31), objectids.UserIDFromTestNumber(32)}},
		Channels:       []notify.Channel{notify.ChannelBell, notify.ChannelEmail}, RateCapPerHour: 20,
	}
}

func TestRouteWeakeningKinds(t *testing.T) {
	removed := []string{securitysignal.ChangeRouteRemoved}
	narrowed := []string{securitysignal.ChangeRouteNarrowed}
	change := func(f func(*notify.Route)) *notify.Route {
		r := teamRoute()
		f(&r)
		return &r
	}
	before := teamRoute()
	for name, tc := range map[string]struct {
		after *notify.Route
		want  []string
	}{
		"deleted":             {nil, removed},
		"switched off":        {change(func(r *notify.Route) { r.Enabled = false }), removed},
		"emptied":             {change(func(r *notify.Route) { r.Recipients.UserIDs = nil }), removed},
		"higher severity":     {change(func(r *notify.Route) { r.MinSeverity = securitysignal.SeverityHigh }), narrowed},
		"higher confidence":   {change(func(r *notify.Route) { r.MinConfidence = securitysignal.ConfidenceHigh }), narrowed},
		"fewer categories":    {change(func(r *notify.Route) { r.Categories = []string{"access"} }), narrowed},
		"limited to projects": {change(func(r *notify.Route) { r.ProjectIDs = []objectids.ProjectID{objectids.ProjectIDFromTestNumber(12)} }), narrowed},
		"derived dropped":     {change(func(r *notify.Route) { r.IncludeDerived = false }), narrowed},
		"a user dropped":      {change(func(r *notify.Route) { r.Recipients.UserIDs = []objectids.UserID{objectids.UserIDFromTestNumber(31)} }), narrowed},
		"by role instead": {change(func(r *notify.Route) {
			r.Recipients = notify.Recipients{Kind: notify.RecipientRoles, Roles: []string{"admin"}}
		}), narrowed},
		"a channel dropped": {change(func(r *notify.Route) { r.Channels = []notify.Channel{notify.ChannelBell} }), narrowed},
		"a lower cap":       {change(func(r *notify.Route) { r.RateCapPerHour = 5 }), narrowed},
		"renamed":           {change(func(r *notify.Route) { r.Name = "SOC" }), nil},
		"lower severity":    {change(func(r *notify.Route) { r.MinSeverity = securitysignal.SeverityLow }), nil},
		"every category":    {change(func(r *notify.Route) { r.Categories = []string{} }), nil},
		"another category":  {change(func(r *notify.Route) { r.Categories = append(r.Categories, "egress") }), nil},
		"floor types added": {change(func(r *notify.Route) { r.IncludeFloorTypes = true }), nil},
		"a user added": {change(func(r *notify.Route) {
			r.Recipients.UserIDs = []objectids.UserID{objectids.UserIDFromTestNumber(31), objectids.UserIDFromTestNumber(32), objectids.UserIDFromTestNumber(33)}
		}), nil},
		"a channel added": {change(func(r *notify.Route) {
			r.Channels = []notify.Channel{notify.ChannelBell, notify.ChannelEmail, notify.ChannelWebPush}
		}), nil},
		"a higher cap": {change(func(r *notify.Route) { r.RateCapPerHour = 50 }), nil},
	} {
		if got := notify.RouteWeakening(&before, tc.after); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if got := notify.RouteWeakening(nil, &before); got != nil {
		t.Errorf("a create: %v, want none", got)
	}
	off := change(func(r *notify.Route) { r.Enabled = false })
	if got := notify.RouteWeakening(off, nil); got != nil {
		t.Errorf("deleting a route that sent nothing: %v, want none", got)
	}
}

func TestRouteChangeReasonsNameFieldsNeverRecipients(t *testing.T) {
	before := teamRoute()
	after := teamRoute()
	after.Recipients.UserIDs = []objectids.UserID{objectids.UserIDFromTestNumber(31), objectids.UserIDFromTestNumber(99)}
	after.MinSeverity = securitysignal.SeverityHigh
	got := notify.RouteChangeReasons(&before, &after)
	if !slices.Equal(got, []string{"changed:min_severity", "changed:recipients"}) {
		t.Fatalf("reasons %v", got)
	}
	if got := notify.RouteChangeReasons(&before, &before); !slices.Equal(got, []string{"no_change"}) {
		t.Fatalf("an unchanged route: %v", got)
	}
}

func TestCheckFloorRouteRefusesUnroutingAFloorType(t *testing.T) {
	def := teamRoute()
	def.IsDefault, def.IncludeFloorTypes, def.Categories = true, true, []string{}
	def.Recipients = notify.Recipients{Kind: notify.RecipientPermission, Permission: notify.DefaultRecipientPermission}
	if err := notify.CheckFloorRoute(&def, nil); !errors.Is(err, securitysignal.ErrFloorRoute) {
		t.Fatalf("deleting the default route: %v", err)
	}
	for name, f := range map[string]func(*notify.Route){
		"floor types off": func(r *notify.Route) { r.IncludeFloorTypes = false },
		"switched off":    func(r *notify.Route) { r.Enabled = false },
		"one project":     func(r *notify.Route) { r.ProjectIDs = []objectids.ProjectID{objectids.ProjectIDFromTestNumber(4)} },
		"one category":    func(r *notify.Route) { r.Categories = []string{"access"} },
	} {
		after := def
		f(&after)
		if err := notify.CheckFloorRoute(&def, &after); !errors.Is(err, securitysignal.ErrFloorRoute) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
	widened := def
	widened.MinSeverity = securitysignal.SeverityLow
	if err := notify.CheckFloorRoute(&def, &widened); err != nil {
		t.Fatalf("widening: %v", err)
	}
	other := teamRoute()
	if err := notify.CheckFloorRoute(&other, nil); err != nil {
		t.Fatalf("deleting another route: %v", err)
	}
}
