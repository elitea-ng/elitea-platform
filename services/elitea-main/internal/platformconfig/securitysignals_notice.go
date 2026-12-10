package platformconfig

// The chat blocked notice settings (ADR-0058 section 7, story E6.1b, issue
// 2679): what a person is told when a control stops their request. Two keys
// of the `security_signals` section decide it:
//
//   - disclosure_text: a notice says the event was reported when the
//     organisation shows a disclosure (the text is not empty);
//   - notice_show_control_name: a notice may name the control by the name an
//     administrator gave it. Off by default: the notice then names only the
//     kind of control.
//
// Like disclosure_text, the keys live here because the route and the run
// failure frames that send the notice must not reach
// internal/securitysignal/signalconfig; signalconfig names the same keys
// and calls the same rules when the section is saved.

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
)

// KeySecuritySignalsNoticeShowControlName lets a chat blocked notice name
// the control's administrator-chosen name.
const KeySecuritySignalsNoticeShowControlName = "notice_show_control_name"

// noticeShowControlNameBoot is the chart's boot default of the key
// (main.securitySignals.noticeShowControlName), set once at start-up.
var noticeShowControlNameBoot atomic.Bool

// SetSecurityNoticeShowControlNameDefault makes the chart value the default
// of notice_show_control_name: a key never saved reads as it.
// signalconfig.SetBootDefaults calls it.
func SetSecurityNoticeShowControlNameDefault(on bool) { noticeShowControlNameBoot.Store(on) }

// DefaultSecurityNoticeShowControlName is the key before any save.
func DefaultSecurityNoticeShowControlName() bool { return noticeShowControlNameBoot.Load() }

// ValidateSecurityNoticeShowControlName checks a saved value: a boolean.
func ValidateSecurityNoticeShowControlName(raw any) string {
	if _, ok := raw.(bool); !ok {
		return "must be true or false"
	}
	return ""
}

// SecurityNoticeSettings is what a chat blocked notice reads.
type SecurityNoticeSettings struct {
	// Reported is true when the organisation shows a disclosure: the
	// notice then says the event was reported.
	Reported bool
	// ShowControlName lets the notice name the control.
	ShowControlName bool
}

// DefaultSecurityNoticeSettings are the settings before any save (and what
// a notice reads when the section cannot be read).
func DefaultSecurityNoticeSettings() SecurityNoticeSettings {
	return SecurityNoticeSettingsFromValues(nil)
}

// SecurityNoticeSettingsFromValues reads the settings from the stored
// section. A value the save path would refuse reads as the default.
func SecurityNoticeSettingsFromValues(v Values) SecurityNoticeSettings {
	return SecurityNoticeSettings{
		Reported:        SecurityDisclosureTextFromValues(v) != "",
		ShowControlName: v.Bool(KeySecuritySignalsNoticeShowControlName, DefaultSecurityNoticeShowControlName()),
	}
}

// SecurityNoticeReader reads the settings from centry.platform_config,
// cached for DefaultSectionTTL.
type SecurityNoticeReader struct {
	cache *CachedSection[SecurityNoticeSettings]
}

// NewSecurityNoticeReader reads through pool. A nil pool reads the defaults.
func NewSecurityNoticeReader(pool *pgxpool.Pool) *SecurityNoticeReader {
	if pool == nil {
		return &SecurityNoticeReader{}
	}
	return NewSecurityNoticeReaderVia(func(ctx context.Context, sql string, args ...any) (Rows, error) {
		return pool.Query(ctx, sql, args...)
	})
}

// NewSecurityNoticeReaderVia reads through query. A nil query reads the
// defaults.
func NewSecurityNoticeReaderVia(query QueryFunc) *SecurityNoticeReader {
	if query == nil {
		return &SecurityNoticeReader{}
	}
	return &SecurityNoticeReader{cache: NewCachedSection(func(ctx context.Context) (SecurityNoticeSettings, error) {
		values, err := LoadVia(ctx, query, SectionSecuritySignals)
		if err != nil {
			return SecurityNoticeSettings{}, err
		}
		return SecurityNoticeSettingsFromValues(values), nil
	}, DefaultSectionTTL)}
}

// NoticeSettings returns the settings. It never fails: when the section
// cannot be read it answers the last value read, else the defaults, so a
// notice is still shown.
func (r *SecurityNoticeReader) NoticeSettings(ctx context.Context) SecurityNoticeSettings {
	if r == nil || r.cache == nil {
		return DefaultSecurityNoticeSettings()
	}
	s, err := r.cache.Get(ctx)
	if err != nil {
		return DefaultSecurityNoticeSettings()
	}
	return s
}

// Invalidate makes the next read load the section again (a save of the
// section on this replica).
func (r *SecurityNoticeReader) Invalidate() {
	if r != nil && r.cache != nil {
		r.cache.Invalidate()
	}
}
