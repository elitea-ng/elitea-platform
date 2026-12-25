package notify

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// defaultRoute is the route shared 0338 seeds, as the store reads it.
func defaultRoute() Route {
	return Route{
		ID: objectids.V4FromTestNumber[objectids.ObjectID](1), Name: "Default security route", Enabled: true,
		MinSeverity: securitysignal.SeverityHigh, MinConfidence: securitysignal.ConfidenceMedium,
		IncludeFloorTypes: true, IncludeDerived: true,
		Recipients:     Recipients{Kind: RecipientPermission, Permission: DefaultRecipientPermission},
		Channels:       []Channel{ChannelBell, ChannelEmail},
		RateCapPerHour: DefaultRateCapPerHour, IsDefault: true,
	}
}

func view(typ string, severity securitysignal.Severity, confidence securitysignal.Confidence, project int64) SignalView {
	e := securitysignal.Entry{ProjectID: objectids.ProjectIDFromTestNumber(uint64(project)), Signal: securitysignal.Signal{
		Type: typ, Category: categoryOf(typ), Severity: severity, Confidence: confidence,
		Origin: securitysignal.OriginServer,
	}}
	return ViewOf(e)
}

func categoryOf(typ string) string {
	for i := range len(typ) {
		if typ[i] == '.' {
			return typ[:i]
		}
	}
	return typ
}

// The table of ADR-0058 decision 9 and the acceptance criteria of issue
// 2408: the default route takes high and critical of medium confidence or
// above, every floor-type signal and every derived signal; a high signal of
// low confidence matches no default route; a narrowed route excludes the
// signals outside its categories or projects.
func TestMatchTable(t *testing.T) {
	narrowCategory := defaultRoute()
	narrowCategory.ID, narrowCategory.IsDefault, narrowCategory.Categories = objectids.V4FromTestNumber[objectids.ObjectID](2), false, []string{"prompt"}
	narrowProject := defaultRoute()
	narrowProject.ID, narrowProject.IsDefault, narrowProject.ProjectIDs = objectids.V4FromTestNumber[objectids.ObjectID](3), false, []objectids.ProjectID{objectids.ProjectIDFromTestNumber(7)}
	disabled := defaultRoute()
	disabled.ID, disabled.IsDefault, disabled.Enabled = objectids.V4FromTestNumber[objectids.ObjectID](4), false, false
	noFloor := defaultRoute()
	noFloor.ID, noFloor.IsDefault, noFloor.IncludeFloorTypes, noFloor.IncludeDerived = objectids.V4FromTestNumber[objectids.ObjectID](5), false, false, false

	cases := []struct {
		name   string
		route  Route
		signal SignalView
		want   bool
	}{
		{"high of medium confidence", defaultRoute(), view("prompt.injection", "high", "medium", 7), true},
		{"critical of high confidence", defaultRoute(), view("prompt.injection", "critical", "high", 7), true},
		{"high of low confidence", defaultRoute(), view("prompt.injection", "high", "low", 7), false},
		{"critical of low confidence", defaultRoute(), view("prompt.injection", "critical", "low", 7), false},
		{"medium of high confidence", defaultRoute(), view("prompt.injection", "medium", "high", 7), false},
		{"info of high confidence", defaultRoute(), view("access.authz_denied", "info", "high", 7), false},
		{"high with no detector from the server", defaultRoute(), view("access.authz_denied", "high", "", 7), true},
		{"high with no detector from a client", defaultRoute(),
			SignalView{Type: "client.tamper", Category: "client", Severity: "high", Origin: securitysignal.OriginClient, ProjectID: objectids.ProjectIDFromTestNumber(7)}, false},
		{"floor type of low severity", defaultRoute(), view("platform.control_disabled", "low", "low", 0), true},
		{"floor type with no confidence", defaultRoute(), view("platform.chain_broken", "info", "", 0), true},
		{"break-glass floor type", defaultRoute(), view("access.break_glass_activated", "medium", "low", 0), true},
		{"derived of low confidence", defaultRoute(), view("derived.authn_burst", "medium", "low", 7), true},
		{"derived of info severity", defaultRoute(), view("derived.secret_exposure", "info", "", 0), true},
		{"platform.sink_test is not a floor type", defaultRoute(), view("platform.sink_test", "info", "", 0), false},

		{"category route, its category", narrowCategory, view("prompt.injection", "high", "high", 7), true},
		{"category route, another category", narrowCategory, view("access.authz_denied", "critical", "high", 7), false},
		{"category route, a floor type of another category", narrowCategory, view("platform.control_disabled", "critical", "high", 0), false},
		{"category route, a derived signal", narrowCategory, view("derived.authn_burst", "high", "high", 7), false},
		{"project route, its project", narrowProject, view("prompt.injection", "high", "high", 7), true},
		{"project route, another project", narrowProject, view("prompt.injection", "high", "high", 8), false},
		{"project route, the platform partition", narrowProject, view("platform.control_disabled", "critical", "", 0), false},

		{"disabled route", disabled, view("prompt.injection", "critical", "high", 7), false},
		{"route without floor types, a low floor signal", noFloor, view("platform.control_disabled", "low", "low", 0), false},
		{"route without derived, a low derived signal", noFloor, view("derived.authn_burst", "medium", "low", 7), false},
		{"route without derived, a high derived signal", noFloor, view("derived.authn_burst", "high", "high", 7), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Matches(tc.route, tc.signal); got != tc.want {
				t.Fatalf("Matches = %v, want %v (signal %+v)", got, tc.want, tc.signal)
			}
		})
	}
}

// Match keeps the order of the routes and drops the ones that do not match.
func TestMatchReturnsTheMatchingRoutesInOrder(t *testing.T) {
	narrow := defaultRoute()
	narrow.ID, narrow.IsDefault, narrow.Categories = objectids.V4FromTestNumber[objectids.ObjectID](2), false, []string{"access"}
	got := Match([]Route{defaultRoute(), narrow}, view("prompt.injection", "high", "medium", 7))
	if len(got) != 1 || got[0].ID != objectids.V4FromTestNumber[objectids.ObjectID](1) {
		t.Fatalf("Match = %+v, want the default route only", got)
	}
	if got := Match([]Route{defaultRoute(), narrow}, view("prompt.injection", "high", "low", 7)); len(got) != 0 {
		t.Fatalf("a high signal of low confidence matched %+v", got)
	}
}

func TestViewOfSetsTheFloorDerivedAndClass(t *testing.T) {
	floor := view("platform.control_disabled", "high", "", 0)
	if !floor.Floor || floor.Derived || floor.Class() != ClassFloor {
		t.Fatalf("floor view = %+v (class %s)", floor, floor.Class())
	}
	derived := view("derived.authn_burst", "high", "", 3)
	if derived.Floor || !derived.Derived || derived.Class() != ClassStandard {
		t.Fatalf("derived view = %+v (class %s)", derived, derived.Class())
	}
}

func TestValidateRefusesARouteThatDoesNotFitTheTable(t *testing.T) {
	if err := defaultRoute().Validate(); err != nil {
		t.Fatalf("the default route is invalid: %v", err)
	}
	mutate := map[string]func(*Route){
		"empty name":            func(r *Route) { r.Name = " " },
		"unknown severity":      func(r *Route) { r.MinSeverity = "severe" },
		"unknown confidence":    func(r *Route) { r.MinConfidence = "sure" },
		"no channel":            func(r *Route) { r.Channels = nil },
		"unknown channel":       func(r *Route) { r.Channels = []Channel{"sms"} },
		"repeated channel":      func(r *Route) { r.Channels = []Channel{ChannelBell, ChannelBell} },
		"reserved mobile_push":  func(r *Route) { r.Channels = []Channel{ChannelMobilePush} },
		"mobile_push with bell": func(r *Route) { r.Channels = []Channel{ChannelBell, ChannelMobilePush} },
		"zero cap":              func(r *Route) { r.RateCapPerHour = 0 },
		"cap above the bound":   func(r *Route) { r.RateCapPerHour = MaxRateCapPerHour + 1 },
		"category with a dot":   func(r *Route) { r.Categories = []string{"prompt.injection"} },
		"permission and users":  func(r *Route) { r.Recipients.UserIDs = []objectids.UserID{objectids.UserIDFromTestNumber(4)} },
		"users with a zero id":  func(r *Route) { r.Recipients = Recipients{Kind: RecipientUsers, UserIDs: []objectids.UserID{{}}} },
		"roles with a permission": func(r *Route) {
			r.Recipients = Recipients{Kind: RecipientRoles, Roles: []string{"admin"}, Permission: "x"}
		},
		"unknown recipient kind": func(r *Route) { r.Recipients = Recipients{Kind: "team"} },
	}
	if slices.Contains(defaultRoute().Channels, ChannelMobilePush) {
		t.Error("the default route names the reserved mobile_push channel")
	}
	for name, change := range mutate {
		r := defaultRoute()
		change(&r)
		if err := r.Validate(); !errors.Is(err, ErrInvalidRoute) {
			t.Errorf("%s: Validate = %v, want ErrInvalidRoute", name, err)
		}
	}
}

// ConfidenceRank is the rule evaluator's order.
func TestConfidenceRank(t *testing.T) {
	for _, tc := range []struct {
		c      securitysignal.Confidence
		origin string
		want   int
	}{
		{"low", "server", 0}, {"medium", "server", 1}, {"high", "client", 2},
		{"", "server", 2}, {"", "", 2}, {"", "client", -1}, {"", "client_attested", -1}, {"bogus", "server", -1},
	} {
		if got := ConfidenceRank(tc.c, tc.origin); got != tc.want {
			t.Errorf("ConfidenceRank(%q, %q) = %d, want %d", tc.c, tc.origin, got, tc.want)
		}
	}
}
