package upgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CREATE DATABASE ... TEMPLATE copies the data and not what is kept beside it:
// the ACL of the database, the settings of ALTER DATABASE ... SET and of
// ALTER ROLE ... IN DATABASE ... SET (pg_db_role_setting), the connection limit
// and the comment. A copy without them would be a database that the app role
// may not open, or that runs with another search_path. They are read from the
// original before the guard, saved through the Ledger, and replayed on the copy.

// aclRecord is what is kept beside a database.
type aclRecord struct {
	Owner      string         `json:"owner"`
	Tablespace string         `json:"tablespace,omitempty"`
	ConnLimit  int            `json:"conn_limit"`
	Comment    string         `json:"comment,omitempty"`
	HasACL     bool           `json:"has_acl"`
	ACL        []aclEntry     `json:"acl,omitempty"`
	Settings   []settingEntry `json:"settings,omitempty"`
}

// aclEntry is one grant: a privilege of the database to a role, or to PUBLIC.
type aclEntry struct {
	Grantee   string `json:"grantee"`
	Privilege string `json:"privilege"`
	Grantable bool   `json:"grantable,omitempty"`
}

// settingEntry is the settings of one role in the database. Role is empty for
// the settings of every role.
type settingEntry struct {
	Role   string   `json:"role,omitempty"`
	Config []string `json:"config"`
}

// kindACL is the Ledger kind of the record, key = the name of the original.
const kindACL = "dbacl"

const publicGrantee = "PUBLIC"

// readRecord reads what is kept beside the database name.
func readRecord(ctx context.Context, conn *pgx.Conn, name string) (aclRecord, error) {
	var rec aclRecord
	err := conn.QueryRow(ctx, `
SELECT pg_get_userbyid(d.datdba), t.spcname, d.datconnlimit,
       COALESCE(shobj_description(d.oid, 'pg_database'), ''), d.datacl IS NOT NULL
  FROM pg_database AS d JOIN pg_tablespace AS t ON t.oid = d.dattablespace
 WHERE d.datname = $1`, name).Scan(&rec.Owner, &rec.Tablespace, &rec.ConnLimit, &rec.Comment, &rec.HasACL)
	if err != nil {
		return rec, fmt.Errorf("read the settings of database %q: %w", name, err)
	}
	rows, err := conn.Query(ctx, `
SELECT CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END, a.privilege_type, a.is_grantable
  FROM pg_database AS d, aclexplode(d.datacl) AS a
 WHERE d.datname = $1
 ORDER BY 1, 2`, name)
	if err != nil {
		return rec, fmt.Errorf("read the ACL of database %q: %w", name, err)
	}
	for rows.Next() {
		var e aclEntry
		if err := rows.Scan(&e.Grantee, &e.Privilege, &e.Grantable); err != nil {
			rows.Close()
			return rec, err
		}
		// A role that was dropped shows as "unknown (OID=n)": nothing to grant.
		if strings.HasPrefix(e.Grantee, "unknown (OID=") {
			continue
		}
		rec.ACL = append(rec.ACL, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rec, err
	}
	srows, err := conn.Query(ctx, `
SELECT COALESCE(pg_get_userbyid(NULLIF(s.setrole, 0)), ''), s.setconfig
  FROM pg_db_role_setting AS s JOIN pg_database AS d ON d.oid = s.setdatabase
 WHERE d.datname = $1
 ORDER BY 1`, name)
	if err != nil {
		return rec, fmt.Errorf("read the role settings of database %q: %w", name, err)
	}
	defer srows.Close()
	for srows.Next() {
		var s settingEntry
		if err := srows.Scan(&s.Role, &s.Config); err != nil {
			return rec, err
		}
		if strings.HasPrefix(s.Role, "unknown (OID=") {
			continue
		}
		rec.Settings = append(rec.Settings, s)
	}
	return rec, srows.Err()
}

// hasRoleSettings says that the record holds the settings of a role (not only
// of the database), which an ALTER ROLE needs a right for.
func (r aclRecord) hasRoleSettings() bool {
	for _, s := range r.Settings {
		if s.Role != "" {
			return true
		}
	}
	return false
}

var (
	privilegeNames = map[string]bool{"CONNECT": true, "CREATE": true, "TEMPORARY": true}
	gucName        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$`)
	// listQuoted are the settings whose stored value is already in the form of a
	// list (GUC_LIST_QUOTE). pg_dump writes them as they are, and so does this.
	// listValue is what such a value may hold: names (also quoted), commas, dots,
	// dollar signs, spaces, the star and the quote of a quoted name. A value
	// with a semicolon, a backslash, a hyphen or a comment is not replayed, so a damaged
	// record cannot add a statement.
	listValue  = regexp.MustCompile(`^[A-Za-z0-9_$ ,."'*]*$`)
	listQuoted = map[string]bool{
		"search_path": true, "temp_tablespaces": true, "session_preload_libraries": true,
		"shared_preload_libraries": true, "local_preload_libraries": true,
		"synchronous_standby_names": true, "debug_io_direct": true,
	}
)

// replay puts the record on a database. Each statement is idempotent, so a
// replay that a kill cut is done again from the start.
func replay(ctx context.Context, conn *pgx.Conn, name string, rec aclRecord) error {
	if rec.HasACL {
		if _, err := conn.Exec(ctx, "REVOKE ALL ON DATABASE "+ident(name)+" FROM PUBLIC"); err != nil {
			return fmt.Errorf("replay the ACL of %q: %w", name, err)
		}
		for _, e := range rec.ACL {
			if e.Grantee == rec.Owner {
				continue // the owner holds everything already
			}
			if !privilegeNames[e.Privilege] {
				return fmt.Errorf("replay the ACL of %q: unknown privilege %q", name, e.Privilege)
			}
			grantee := publicGrantee
			if e.Grantee != publicGrantee {
				grantee = ident(e.Grantee)
			}
			sql := fmt.Sprintf("GRANT %s ON DATABASE %s TO %s", e.Privilege, ident(name), grantee)
			if e.Grantable {
				sql += " WITH GRANT OPTION"
			}
			if _, err := conn.Exec(ctx, sql); err != nil {
				return fmt.Errorf("replay the ACL of %q: %w", name, err)
			}
		}
	}
	for _, s := range rec.Settings {
		for _, kv := range s.Config {
			key, value, ok := strings.Cut(kv, "=")
			if !ok || !gucName.MatchString(key) {
				return fmt.Errorf("replay the settings of %q: %q is not a setting", name, truncate(kv, 40))
			}
			literal := "'" + strings.ReplaceAll(value, "'", "''") + "'"
			if listQuoted[strings.ToLower(key)] {
				if !listValue.MatchString(value) {
					return fmt.Errorf("replay the settings of %q: the value of %s holds a character that is not replayed", name, key)
				}
				literal = value
			}
			var sql string
			if s.Role == "" {
				sql = fmt.Sprintf("ALTER DATABASE %s SET %s TO %s", ident(name), key, literal)
			} else {
				sql = fmt.Sprintf("ALTER ROLE %s IN DATABASE %s SET %s TO %s", ident(s.Role), ident(name), key, literal)
			}
			if _, err := conn.Exec(ctx, sql); err != nil {
				return fmt.Errorf("replay the settings of %q (%s): %w", name, key, err)
			}
		}
	}
	if rec.ConnLimit != -1 {
		if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER DATABASE %s WITH CONNECTION LIMIT %d", ident(name), rec.ConnLimit)); err != nil {
			return fmt.Errorf("replay the connection limit of %q: %w", name, err)
		}
	}
	if rec.Comment != "" {
		if _, err := conn.Exec(ctx, "COMMENT ON DATABASE "+ident(name)+" IS '"+strings.ReplaceAll(rec.Comment, "'", "''")+"'"); err != nil {
			return fmt.Errorf("replay the comment of %q: %w", name, err)
		}
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// savedRecord reads back the record that Guard saved for the original d.
func savedRecord(ctx context.Context, env Env, d Database) (aclRecord, error) {
	all, err := env.Ledger.Saved(ctx, ScopeRun, kindACL)
	if err != nil {
		return aclRecord{}, err
	}
	raw, ok := all[d.Name]
	if !ok {
		return aclRecord{}, fmt.Errorf("the settings of database %q were not saved: the guard has not run", d.Name)
	}
	var rec aclRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return aclRecord{}, fmt.Errorf("read the saved settings of database %q: %w", d.Name, err)
	}
	return rec, nil
}
