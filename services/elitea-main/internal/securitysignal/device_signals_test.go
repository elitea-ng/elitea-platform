package securitysignal

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
)

// E9.8b: every (toolkit, outcome kind) pair of the closed enumeration maps
// to its device signal, or to none.
func TestDeviceSignalTypeTable(t *testing.T) {
	kinds := []string{"ok", "declined", "refused_secure_field", "refused_policy", "refused_scheme",
		"refused_egress", "rejected", "failed", "", "teleported"}
	want := map[string]map[string]string{
		localturn.DeviceToolkitComputer: {
			"refused_secure_field": TypeDeviceSecureFieldRefused, "refused_policy": TypeDeviceComputerUseDenied,
			"refused_scheme": TypeDeviceComputerUseDenied, "refused_egress": TypeDeviceComputerUseDenied,
		},
		localturn.DeviceToolkitBrowser: {
			"refused_secure_field": TypeDeviceSecureFieldRefused, "refused_policy": TypeDeviceBrowserActionRejected,
			"refused_scheme": TypeDeviceBrowserActionRejected, "refused_egress": TypeDeviceBrowserActionRejected,
		},
		localturn.DeviceToolkitLocal: {
			"refused_secure_field": TypeDeviceLocalToolRejected, "refused_policy": TypeDeviceLocalToolRejected,
			"refused_scheme": TypeDeviceLocalToolRejected, "refused_egress": TypeDeviceLocalToolRejected,
		},
		"mcp": {},
	}
	for toolkit, byKind := range want {
		for _, kind := range kinds {
			got, ok := DeviceSignalType(toolkit, kind)
			expected, expectedOK := byKind[kind]
			if got != expected || ok != expectedOK {
				t.Errorf("DeviceSignalType(%q, %q) = %q, %t; want %q, %t", toolkit, kind, got, ok, expected, expectedOK)
			}
		}
	}
	// Every derived type is in the registry, with disposition blocked.
	for _, name := range []string{TypeDeviceSecureFieldRefused, TypeDeviceComputerUseDenied,
		TypeDeviceBrowserActionRejected, TypeDeviceLocalToolRejected} {
		typ, ok := Builtin().Lookup(name)
		if !ok || !slices.Contains(typ.Dispositions, DispositionBlocked) {
			t.Errorf("%s: registered %t, dispositions %v; want blocked", name, ok, typ.Dispositions)
		}
	}
}

func deviceCommit() localturn.DeviceCommit {
	return localturn.DeviceCommit{
		ProjectID: objectids.ProjectIDFromTestNumber(uint64(3)), ActorUserID: objectids.UserIDFromTestNumber(42), ExecutionID: "exec-2700", SignalContract: 1,
		Steps: []localturn.DeviceStep{
			{StepKey: "run-1", Toolkit: "computer", Tool: "computer_type", OutcomeKind: "refused_secure_field", BundleID: "com.Example.Notes"},
			{StepKey: "run-2", Toolkit: "browser", Tool: "browser_type", OutcomeKind: "refused_secure_field"},
			{StepKey: "run-3", Toolkit: "computer", Tool: "computer_click", OutcomeKind: "ok", BundleID: "com.example.notes"},
			{StepKey: "run-4", Toolkit: "computer", Tool: "computer_key", OutcomeKind: "refused_policy", BundleID: "/Users/nc-plant/App.app"},
			{StepKey: "run-5", Toolkit: "browser", Tool: "browser_open", OutcomeKind: "refused_scheme"},
			{StepKey: "run-6", Toolkit: "local", Tool: "shell", OutcomeKind: "refused_policy"},
			{StepKey: "run-7", Toolkit: "local", Tool: "shell", OutcomeKind: "rejected"},
			{StepKey: "run-8", Toolkit: "browser", Tool: "nc-plant<&>", OutcomeKind: "refused_egress"},
		},
	}
}

func TestDeriveDeviceSignals(t *testing.T) {
	signals := DeriveDeviceSignals(deviceCommit())
	var types []string
	for _, in := range signals {
		types = append(types, in.Type)
		if in.Origin != OriginClient || in.Disposition != DispositionBlocked || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(3)) ||
			in.ExecutionID != "exec-2700" || in.Actor != (InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(42), Role: "subject"}) {
			t.Fatalf("signal = %+v", in)
		}
		assertNoPlanted(t, in)
	}
	wantTypes := []string{TypeDeviceSecureFieldRefused, TypeDeviceSecureFieldRefused, TypeDeviceComputerUseDenied,
		TypeDeviceBrowserActionRejected, TypeDeviceLocalToolRejected, TypeDeviceBrowserActionRejected}
	if !slices.Equal(types, wantTypes) {
		t.Fatalf("types = %v, want %v", types, wantTypes)
	}
	if want := []string{"tool:computer_type", "toolkit:computer", "outcome_kind:refused_secure_field", "bundle:com.example.notes"}; !slices.Equal(signals[0].Labels, want) {
		t.Fatalf("labels = %v, want %v", signals[0].Labels, want)
	}
	// A bundle id that is not one (a path) is left out.
	if want := []string{"tool:computer_key", "toolkit:computer", "outcome_kind:refused_policy"}; !slices.Equal(signals[2].Labels, want) {
		t.Fatalf("labels = %v, want %v", signals[2].Labels, want)
	}
	// A tool name outside the grammar is dropped, never stored.
	if want := []string{"toolkit:browser", "outcome_kind:refused_egress"}; !slices.Equal(signals[5].Labels, want) {
		t.Fatalf("labels = %v, want %v", signals[5].Labels, want)
	}
	// The event id is the execution, the step and the type: the same commit
	// again gives the same ids.
	again := DeriveDeviceSignals(deviceCommit())
	for i := range signals {
		if again[i].EventID != signals[i].EventID {
			t.Fatalf("event id %d changed: %s / %s", i, signals[i].EventID, again[i].EventID)
		}
	}
	if signals[0].EventID == signals[1].EventID {
		t.Fatal("two steps share an event id")
	}
}

func TestDeriveDeviceSignalsBelowTheContract(t *testing.T) {
	for name, mutate := range map[string]func(*localturn.DeviceCommit){
		"no contract":  func(c *localturn.DeviceCommit) { c.SignalContract = 0 },
		"no person":    func(c *localturn.DeviceCommit) { c.ActorUserID = objectids.UserID{} },
		"no project":   func(c *localturn.DeviceCommit) { c.ProjectID = objectids.ProjectIDFromTestNumber(uint64(0)) },
		"no execution": func(c *localturn.DeviceCommit) { c.ExecutionID = "" },
	} {
		commit := deviceCommit()
		mutate(&commit)
		if got := DeriveDeviceSignals(commit); len(got) != 0 {
			t.Errorf("%s: %d signals, want none", name, len(got))
		}
	}
}

func TestBundleIDGrammar(t *testing.T) {
	for in, want := range map[string]string{
		"com.apple.TextEdit":        "com.apple.textedit",
		"org.mozilla.firefox":       "org.mozilla.firefox",
		"com.microsoft.VSCode-beta": "com.microsoft.vscode-beta",
		"com.jetbrains.intellij_ce": "com.jetbrains.intellij_ce",
		// A Windows package family name.
		"Microsoft.WindowsNotepad_8wekyb3d8bbwe": "microsoft.windowsnotepad_8wekyb3d8bbwe",
	} {
		if got, ok := BundleID(in); !ok || got != want {
			t.Errorf("BundleID(%q) = %q, %t; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "notes", "com..apple", ".com.apple", "com.apple.", "/Users/a/App.app",
		"com.apple TextEdit", "_com.apple", "-com.apple", "Microsoft.WindowsNotepad_8wekyb3d8bbwe!App", "com.apple.<&>", "C:\\Program Files\\x.exe"} {
		if got, ok := BundleID(in); ok {
			t.Errorf("BundleID(%q) = %q; want refused", in, got)
		}
	}
}
