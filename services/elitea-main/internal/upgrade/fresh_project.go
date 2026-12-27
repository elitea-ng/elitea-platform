package upgrade

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

// FreshInstall is what the translator of the settings does for a FRESH
// installation (an empty database converted in place), where nobody has a number
// to translate: the first project, "Default Project", takes the GUID of the
// public project setting when the setting holds a GUID, so a values file can name
// the project before it exists. Without the setting the GUID stays random, and
// the log names it. The orchestrator calls the three parts when the translator
// has them. An upgrade of an existing database never calls them: a setting never
// renames a project.
type FreshInstall interface {
	// CheckFresh reads the environment only. It runs before anything is written,
	// and refuses a setting that is no GUID (the old number 1 is allowed: a values
	// file of the previous release may still hold it).
	CheckFresh(ctx context.Context, env Env) error
	// NameFirstProject runs after the migrations and before the conversion: the
	// first project gets the GUID of the setting.
	NameFirstProject(ctx context.Context, env Env) error
	// SettleFresh runs after the conversion: it translates the old number 1 as an
	// upgrade does, and logs the GUID of the first project.
	SettleFresh(ctx context.Context, env Env) error
}

var _ FreshInstall = (*SettingsTranslatorPg)(nil)

// freshValue is the public project setting of a fresh installation.
type freshValue struct {
	// name is the variable that holds it, "" when none is set.
	name string
	// guid is the setting as a lower-case GUID, "" when it is not a GUID.
	guid string
	// one says that the setting holds the old number 1.
	one bool
}

// freshSetting reads the public project setting of the environment. Two
// variables of the setting that disagree are a refusal, as in an upgrade.
func (t *SettingsTranslatorPg) freshSetting() (freshValue, error) {
	var out freshValue
	var first string
	for _, s := range upgradesettings.Catalog() {
		if s.Key != "public_project" {
			continue
		}
		for _, name := range s.Names {
			raw, present := t.Lookup(name)
			raw = strings.TrimSpace(raw)
			if !present || raw == "" {
				continue
			}
			if first != "" && !strings.EqualFold(first, raw) {
				return freshValue{}, Refusef("%s=%s and %s=%s name different projects, and they are one setting", out.name, truncated(first), name, truncated(raw))
			}
			if first != "" {
				continue
			}
			first, out.name = raw, name
			if id, err := objectids.ParseProjectID(raw); err == nil && id.Valid() {
				out.guid = strings.ToLower(id.String())
				continue
			}
			if n, ok := upgradesettings.ParseNumber(raw); ok && n == 1 {
				out.one = true
				continue
			}
			return freshValue{}, Refusef("%s holds %q, which is no project GUID. This is a new installation, so its first project takes the GUID that you set: "+
				"set %s to a GUID in lower case (for example %s) or remove it, and read the GUID of the project in the log of this job. "+
				"Nothing was written", name, truncated(raw), name, "0f8a6c1e-3b52-4d7a-9c04-5e1b2a7d8f60")
		}
	}
	return out, nil
}

// CheckFresh implements FreshInstall.
func (t *SettingsTranslatorPg) CheckFresh(_ context.Context, _ Env) error {
	_, err := t.freshSetting()
	return err
}

// NameFirstProject implements FreshInstall.
func (t *SettingsTranslatorPg) NameFirstProject(ctx context.Context, env Env) error {
	value, err := t.freshSetting()
	if err != nil {
		return err
	}
	if value.guid == "" {
		return nil
	}
	conn, err := t.connectMain(ctx, env)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tag, err := conn.Exec(ctx, `UPDATE centry.project SET uuid = $1 WHERE id = (SELECT min(id) FROM centry.project)`, value.guid)
	if err != nil {
		return fmt.Errorf("name the first project after %s: %w", value.name, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("name the first project after %s: the new database has no first project", value.name)
	}
	env.Log.InfoContext(ctx, "fresh install: the first project takes the GUID of the setting", "variable", value.name, "guid", value.guid)
	return nil
}

// SettleFresh implements FreshInstall.
func (t *SettingsTranslatorPg) SettleFresh(ctx context.Context, env Env) error {
	value, err := t.freshSetting()
	if err != nil {
		return err
	}
	main, ok := env.Run.Main()
	if !ok {
		return fmt.Errorf("%w: the run has no main database", ErrUsage)
	}
	if value.one || value.name == "" {
		// A values file of the previous release (the number 1), or no setting at
		// all: translate it as an upgrade does, so that the server starts. An empty
		// setting keeps its meaning, the first project, and the default is stored.
		if err := t.translateIn(ctx, env, main.Name); err != nil {
			return err
		}
	}
	conn, err := t.connectMain(ctx, env)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	guid, exists, err := mappedGUID(ctx, conn, upgradesettings.KindProject, 1)
	if err != nil {
		return fmt.Errorf("read the GUID of the first project: %w", err)
	}
	switch {
	case !exists:
		return errors.New("the first project has no GUID in the mapping of the new database")
	case value.guid != "" && guid != value.guid:
		return fmt.Errorf("the first project has the GUID %s, not %s of %s", guid, value.guid, value.name)
	case value.name == "":
		env.Log.InfoContext(ctx, "fresh install: the public project setting is not set, so the first project is the public project, as it always was; nothing needs to be done",
			"first_project_guid", guid)
	}
	return nil
}

func (t *SettingsTranslatorPg) connectMain(ctx context.Context, env Env) (*pgx.Conn, error) {
	main, ok := env.Run.Main()
	if !ok {
		return nil, fmt.Errorf("%w: the run has no main database", ErrUsage)
	}
	return t.connect(ctx, main.Name)
}

// FreshMarker is what a mode detector gives a fresh installation so that a start
// that is stopped between the migrations and the conversion is still taken for a
// fresh one (issue 4692). A detector that has none keeps the old behaviour.
type FreshMarker interface {
	// MarkFresh runs before the first migration. It refuses (ErrRefused) a
	// database that has a history and no marker, and it is safe to call again.
	MarkFresh(ctx context.Context) error
	// ConversionStarted says that the conversion of this fresh installation has
	// recorded a unit: the migrations are finished then, and only the conversion
	// goes on.
	ConversionStarted(ctx context.Context) (bool, error)
}
