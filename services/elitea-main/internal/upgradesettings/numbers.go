package upgradesettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// Some settings are not variables but files that the operator mounts (the block
// in the file named by ELITEA_ENTRA_AGENT_ID_CONFIG_FILE). The upgrade cannot
// read a file of the server, and the operator cannot know a GUID before the
// upgrade. So the upgrade stores the number of every project with its GUID, and
// the server translates a number it finds in such a file with that.
//
// The map has its own section, so that Load, which reads one Entry for each key
// of Section, never meets it. The app role can read it: it is a row of
// centry.platform_config, as the stored settings are. (The kept table
// elitea_audit.guid_number_map is the owner's, and the app role cannot read it.)

// NumbersSection is the section of the stored project numbers.
const NumbersSection = "upgrade_project_numbers"

// numbersKey is the key of the one row that holds the map.
const numbersKey = "projects"

// SaveProjectNumbers stores the GUID of every project number. A second save
// replaces the first, so a run that is made again leaves one row.
func SaveProjectNumbers(ctx context.Context, ex Executor, numbers map[int64]string) error {
	text := make(map[string]string, len(numbers))
	for n, guid := range numbers {
		text[strconv.FormatInt(n, 10)] = guid
	}
	raw, err := json.Marshal(text)
	if err != nil {
		return err
	}
	if _, err := ex.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), $4)
ON CONFLICT (section, key)
DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
		NumbersSection, numbersKey, string(raw), savedBy); err != nil {
		return fmt.Errorf("store the project numbers: %w", err)
	}
	return nil
}

// LoadProjectNumbers reads the map. A database that was never upgraded has none:
// the map is empty and no number names a project.
func LoadProjectNumbers(ctx context.Context, q Querier) (map[int64]string, error) {
	rows, err := q.Query(ctx, `SELECT value FROM centry.platform_config WHERE section = $1 AND key = $2`, NumbersSection, numbersKey)
	if err != nil {
		if missing(err) {
			return map[int64]string{}, nil
		}
		return nil, fmt.Errorf("read the stored project numbers: %w", err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var text map[string]string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, fmt.Errorf("read the stored project numbers: %w", err)
		}
		for key, guid := range text {
			n, ok := ParseNumber(key)
			if !ok || !IsGUID(guid) {
				return nil, errors.New("the stored project numbers hold an entry that is not a number and a GUID")
			}
			out[n] = guid
		}
	}
	if err := rows.Err(); err != nil {
		if missing(err) {
			return map[int64]string{}, nil
		}
		return nil, fmt.Errorf("read the stored project numbers: %w", err)
	}
	return out, nil
}
