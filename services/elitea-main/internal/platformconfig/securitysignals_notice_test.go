package platformconfig

import (
	"context"
	"errors"
	"testing"
)

// AC (E6.1b #2679): reported follows the disclosure text (the default text
// when never saved, false when emptied); the control name is off by
// default and only a boolean turns it on.
func TestSecurityNoticeSettingsFromValues(t *testing.T) {
	t.Cleanup(func() { SetSecurityNoticeShowControlNameDefault(false) })
	for name, tc := range map[string]struct {
		values Values
		want   SecurityNoticeSettings
	}{
		"never saved":        {Values{}, SecurityNoticeSettings{Reported: true}},
		"disclosure emptied": {Values{KeySecuritySignalsDisclosureText: ""}, SecurityNoticeSettings{}},
		"own disclosure":     {Values{KeySecuritySignalsDisclosureText: "Recorded."}, SecurityNoticeSettings{Reported: true}},
		"name on": {Values{KeySecuritySignalsNoticeShowControlName: true},
			SecurityNoticeSettings{Reported: true, ShowControlName: true}},
		"name as text reads as default": {Values{KeySecuritySignalsNoticeShowControlName: "true"},
			SecurityNoticeSettings{Reported: true}},
	} {
		if got := SecurityNoticeSettingsFromValues(tc.values); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
	SetSecurityNoticeShowControlNameDefault(true)
	if !SecurityNoticeSettingsFromValues(nil).ShowControlName {
		t.Error("the boot default is not the default")
	}
	if SecurityNoticeSettingsFromValues(Values{KeySecuritySignalsNoticeShowControlName: false}).ShowControlName {
		t.Error("a saved false does not win over the boot default")
	}
}

func TestValidateSecurityNoticeShowControlName(t *testing.T) {
	for _, ok := range []any{true, false} {
		if reason := ValidateSecurityNoticeShowControlName(ok); reason != "" {
			t.Errorf("%v refused: %s", ok, reason)
		}
	}
	for _, bad := range []any{"true", float64(1), nil} {
		if ValidateSecurityNoticeShowControlName(bad) == "" {
			t.Errorf("%v accepted", bad)
		}
	}
}

// The reader reads the section and never fails: a read error answers the
// defaults, so the notice is still sent.
func TestSecurityNoticeReader(t *testing.T) {
	reader := NewSecurityNoticeReaderVia(func(context.Context, string, ...any) (Rows, error) {
		return &fakeRows{rows: [][2]string{
			{KeySecuritySignalsDisclosureText, `""`},
			{KeySecuritySignalsNoticeShowControlName, `true`},
		}}, nil
	})
	if got := reader.NoticeSettings(context.Background()); got != (SecurityNoticeSettings{ShowControlName: true}) {
		t.Errorf("read = %+v", got)
	}
	failing := NewSecurityNoticeReaderVia(func(context.Context, string, ...any) (Rows, error) {
		return nil, errors.New("down")
	})
	if got := failing.NoticeSettings(context.Background()); got != DefaultSecurityNoticeSettings() {
		t.Errorf("a failed read = %+v, want the defaults", got)
	}
	var none *SecurityNoticeReader
	if got := none.NoticeSettings(context.Background()); got != DefaultSecurityNoticeSettings() {
		t.Errorf("nil reader = %+v", got)
	}
}
