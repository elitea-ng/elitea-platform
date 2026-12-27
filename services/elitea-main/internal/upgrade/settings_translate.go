package upgrade

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

// settingsEnvDatabaseURL is the DSN of the platform database. Only the database name of
// it is replaced: the translation is written to the copy.
const settingsEnvDatabaseURL = "DATABASE_URL"

// SettingsTranslatorPg is the SettingsTranslator of the upgrade (A2.4). It runs inside the
// window, after the conversion, on the copy of the main database.
type SettingsTranslatorPg struct {
	// Lookup reads the environment of the job.
	Lookup upgradesettings.Lookup
	// Connect opens a connection to a database of the platform's server. The
	// default connects with DATABASE_URL and replaces the database name.
	Connect func(ctx context.Context, database string) (*pgx.Conn, error)
}

var _ SettingsTranslator = (*SettingsTranslatorPg)(nil)

// heldSetting is one setting that the job's environment holds.
type heldSetting struct {
	setting upgradesettings.Setting
	names   []string
	old     string
}

// Translate translates every setting of the Catalog of upgradesettings that the environment of the
// job holds as an old number, with the mapping of the switch, and stores the
// result in the copy. A number that names no object is stored with no GUID: the
// setting never worked. It does not stop for that, and it does not guess.
//
// Two variables of one setting that disagree are a refusal. The old servers
// would not have started, so a running platform does not have this.
func (t *SettingsTranslatorPg) Translate(ctx context.Context, env Env) error {
	main, ok := env.Run.Main()
	if !ok {
		return fmt.Errorf("%w: the run has no main database", ErrUsage)
	}
	return t.translateIn(ctx, env, main.CopyName())
}

var _ EarlyChecker = (*SettingsTranslatorPg)(nil)

// CheckBeforeWindow reads the environment the way Translate does, and refuses
// what Translate refuses: a variable that is no number and no GUID, and two
// variables of one setting that name different objects. It needs no database,
// so a person reads the refusal before the window opens and not after the
// conversion (issue 4693).
func (t *SettingsTranslatorPg) CheckBeforeWindow(context.Context, Env) error {
	_, err := t.collect()
	return err
}

// translateIn is Translate for the database named: the copy in a window, the
// database itself after the conversion in place of a fresh install.
func (t *SettingsTranslatorPg) translateIn(ctx context.Context, env Env, database string) error {
	log := env.Log
	held, err := t.collect()
	if err != nil {
		return err
	}
	conn, err := t.connect(ctx, database)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("translate the settings: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// The number of every project, with its GUID, is stored whatever the
	// environment holds: a mounted file that names a project by number is read by
	// the server, not by this job, and the server translates it with this map.
	numbers, err := allMappedGUIDs(ctx, tx, upgradesettings.KindProject)
	if err != nil {
		return fmt.Errorf("store the project numbers: %w", err)
	}
	if err := upgradesettings.SaveProjectNumbers(ctx, tx, numbers); err != nil {
		return err
	}
	if len(held) == 0 {
		log.Info("no setting of the environment names an object by its number; the project numbers are stored for the files that do", "projects", len(numbers))
	}
	for _, h := range held {
		var guid string
		var exists bool
		if h.setting.Form == upgradesettings.FormSponsorGroups {
			value, dropped, err := upgradesettings.TranslateSponsorGroups(h.old, func(number int64) (string, bool, error) {
				return mappedGUID(ctx, tx, h.setting.Kind, number)
			})
			if err != nil {
				return fmt.Errorf("translate %s: %w", h.names[0], err)
			}
			for _, number := range dropped {
				log.Warn("an entry of a setting names a project number that is no project of the platform; it never worked and is left out",
					"setting", h.setting.Key, "variable", h.names[0], "number", number)
			}
			guid, exists = value, value != ""
		} else {
			n, _ := upgradesettings.ParseNumber(h.old)
			var err error
			guid, exists, err = mappedGUID(ctx, tx, h.setting.Kind, n)
			if err != nil {
				return fmt.Errorf("translate %s: %w", h.names[0], err)
			}
		}
		entry := upgradesettings.Entry{GUID: guid, Old: h.old, Names: h.names, Run: env.Run.ID}
		if !exists {
			entry.GUID, entry.Reason = "", upgradesettings.ReasonNoObject
			log.Warn("a setting names a number that is no object of the platform; it never worked and the server will ignore it",
				"setting", h.setting.Key, "variable", h.names[0], "number", h.old)
		} else {
			log.Info("a setting is translated to its GUID and stored in the database; the server uses the stored value, and the variable should be set to the GUID",
				"setting", h.setting.Key, "variable", h.names[0], "number", h.old, "guid", guid)
		}
		if err := upgradesettings.Save(ctx, tx, h.setting.Key, entry); err != nil {
			return err
		}
	}
	if err := t.saveDefaultPublicProject(ctx, tx, log, env); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("translate the settings: %w", err)
	}
	return nil
}

// saveDefaultPublicProject stores the default of the public project setting: an
// empty setting always meant the first project (old number 1), and it keeps that
// meaning, so a platform that never set the variable keeps its public project
// without a manual step. Nothing is stored when a variable of the setting is
// set (the person named the project) or when number 1 is no project.
func (t *SettingsTranslatorPg) saveDefaultPublicProject(ctx context.Context, tx pgx.Tx, log *slog.Logger, env Env) error {
	for _, s := range upgradesettings.Catalog() {
		if s.Key != "public_project" {
			continue
		}
		for _, name := range s.Names {
			if raw, present := t.Lookup(name); present && strings.TrimSpace(raw) != "" {
				return nil
			}
		}
		guid, exists, err := mappedGUID(ctx, tx, s.Kind, 1)
		if err != nil {
			return fmt.Errorf("read the GUID of the first project: %w", err)
		}
		if !exists {
			log.Info("the public project setting is not set and the platform has no first project (number 1); no default is stored")
			return nil
		}
		if err := upgradesettings.Save(ctx, tx, s.Key, upgradesettings.Entry{GUID: guid, Old: "1", Run: env.Run.ID, Default: true}); err != nil {
			return err
		}
		log.Info("the public project setting is not set, so the first project of the platform stays the public project, as it always was; "+
			"its GUID is stored in the database and the server and the LLM gateway use it. Nothing needs to be done",
			"setting", s.Key, "guid", guid)
		return nil
	}
	return nil
}

// collect reads the environment. It refuses what the old servers refused.
func (t *SettingsTranslatorPg) collect() ([]heldSetting, error) {
	var out []heldSetting
	for _, s := range upgradesettings.Catalog() {
		var f heldSetting
		for _, name := range s.Names {
			raw, present := t.Lookup(name)
			raw = strings.TrimSpace(raw)
			if !present || raw == "" {
				continue
			}
			if s.Form == upgradesettings.FormSponsorGroups {
				// Several objects in one value: only a value with a project
				// number in it needs the translation, and the other entries stay.
				if !upgradesettings.SponsorGroupsHaveNumbers(raw) {
					continue
				}
				f.old = raw
				f.names = append(f.names, name)
				continue
			}
			if upgradesettings.IsGUID(raw) {
				continue // already a GUID: nothing to translate
			}
			if _, ok := upgradesettings.ParseNumber(raw); !ok {
				return nil, Refusef("%s holds %q, which is not a number of %s: the old servers would not have started with it", name, truncated(raw), s.Kind)
			}
			if f.old != "" && f.old != raw {
				return nil, Refusef("%s=%s and %s=%s name different objects, and they are one setting: the old servers would not have started", f.names[0], f.old, name, raw)
			}
			f.old = raw
			f.names = append(f.names, name)
		}
		if f.old != "" {
			f.setting = s
			out = append(out, f)
		}
	}
	return out, nil
}

func truncated(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

func (t *SettingsTranslatorPg) connect(ctx context.Context, database string) (*pgx.Conn, error) {
	if t.Connect != nil {
		return t.Connect(ctx, database)
	}
	dsn, ok := t.Lookup(settingsEnvDatabaseURL)
	if !ok || dsn == "" {
		return nil, fmt.Errorf("%w: %s is required", ErrUsage, settingsEnvDatabaseURL)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// The cause of a parse error can hold the DSN, so it is not wrapped.
		return nil, fmt.Errorf("%w: %s is not a valid PostgreSQL URL", ErrUsage, settingsEnvDatabaseURL)
	}
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to database %q: %w", database, err)
	}
	return conn, nil
}

// mappedGUID reads the GUID of an object from the mapping of the switch. The
// kept table of the converted database comes first; the helper table of the
// conversion is the other form of the same mapping, and it is there until the
// conversion has finished. exists is false when the mapping holds no such
// number. It is an error when the mapping is not in the database: the settings
// are translated after the conversion.
func mappedGUID(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, kind string, number int64) (guid string, exists bool, err error) {
	var kept, helper bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('elitea_audit.guid_number_map') IS NOT NULL, to_regclass('elitea_switch.guid_map') IS NOT NULL`).
		Scan(&kept, &helper); err != nil {
		return "", false, fmt.Errorf("look for the mapping: %w", err)
	}
	if kept {
		err := q.QueryRow(ctx, `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = $1 AND old_number = $2 LIMIT 1`, kind, number).Scan(&guid)
		switch {
		case err == nil:
			return guid, true, nil
		case errors.Is(err, pgx.ErrNoRows):
			return "", false, nil
		}
		return "", false, fmt.Errorf("read the kept mapping: %w", err)
	}
	if helper {
		err := q.QueryRow(ctx, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = $1 AND project_id = $2 AND old_id = $2`, kind, number).Scan(&guid)
		switch {
		case err == nil:
			return guid, true, nil
		case errors.Is(err, pgx.ErrNoRows):
			return "", false, nil
		}
		return "", false, fmt.Errorf("read the mapping of the conversion: %w", err)
	}
	return "", false, errors.New("the mapping of old numbers to GUIDs is not in the database: the conversion has not run")
}

// allMappedGUIDs reads every number of one kind with its GUID from the same
// mapping as mappedGUID.
func allMappedGUIDs(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, kind string) (map[int64]string, error) {
	var kept, helper bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('elitea_audit.guid_number_map') IS NOT NULL, to_regclass('elitea_switch.guid_map') IS NOT NULL`).
		Scan(&kept, &helper); err != nil {
		return nil, fmt.Errorf("look for the mapping: %w", err)
	}
	var query string
	switch {
	case kept:
		query = `SELECT old_number, guid::text FROM elitea_audit.guid_number_map WHERE kind = $1`
	case helper:
		query = `SELECT old_id, guid::text FROM elitea_switch.guid_map WHERE kind = $1 AND project_id = old_id`
	default:
		return nil, errors.New("the mapping of old numbers to GUIDs is not in the database: the conversion has not run")
	}
	rows, err := q.Query(ctx, query, kind)
	if err != nil {
		return nil, fmt.Errorf("read the mapping: %w", err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var number int64
		var guid string
		if err := rows.Scan(&number, &guid); err != nil {
			return nil, err
		}
		out[number] = guid
	}
	return out, rows.Err()
}
