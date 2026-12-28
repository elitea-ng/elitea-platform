package legacypgvector

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// NumberMapTable is the table that the upgrade wrote: the number every object
// had before the switch to GUIDs (guidswitch.MappingQualified). This package does
// not import guidswitch, so the name is repeated, and a test of guidswitch
// compares the two.
const NumberMapTable = "elitea_audit.guid_number_map"

// ErrNumbersUnreadable says that the table of old numbers exists and the role
// of the server may not read it. The upgrade grants the right (decision 5), so
// this is a deployment whose grants were taken back. A caller that has to name
// a legacy database must stop on it, and not decide that there is none.
var ErrNumbersUnreadable = errors.New("legacypgvector: the server may not read " + NumberMapTable + "; run elitea-migrate again, which grants the right")

// Numbers reads the number a project had before the switch. The legacy store
// named its database project_<number>, and a GUID cannot name it, so the number
// comes from the table that the upgrade left in the platform database. A
// project that has no row there never had such a database.
type Numbers struct{ q Querier }

// NewNumbers makes the reader over the platform database (a pool or a
// transaction).
func NewNumbers(q Querier) *Numbers { return &Numbers{q: q} }

// ready says whether the table is there, and whether this role may read it.
func (n *Numbers) ready(ctx context.Context) (present bool, err error) {
	var readable bool
	if err := n.q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL, COALESCE(to_regclass($1::text) IS NOT NULL AND has_table_privilege($1::text, 'SELECT'), false)`, NumberMapTable).Scan(&present, &readable); err != nil {
		return false, fmt.Errorf("legacypgvector: look for the table of old numbers: %w", err)
	}
	if present && !readable {
		return true, ErrNumbersUnreadable
	}
	return present, nil
}

// Number is the old number of the project. found is false when the table is not
// there (a fresh install) or has no row for the project.
func (n *Numbers) Number(ctx context.Context, project objectids.ProjectID) (number int64, found bool, err error) {
	present, err := n.ready(ctx)
	if err != nil || !present {
		return 0, false, err
	}
	err = n.q.QueryRow(ctx, `SELECT old_number FROM `+NumberMapTable+` WHERE kind = 'project' AND guid = $1`, project).Scan(&number)
	switch {
	case isNoRows(err):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("legacypgvector: read the old number of a project: %w", err)
	}
	return number, true, nil
}

// Project is the project that had this number. found is false when no project
// had it: the database of such a number belongs to nobody.
func (n *Numbers) Project(ctx context.Context, number int64) (project objectids.ProjectID, found bool, err error) {
	present, err := n.ready(ctx)
	if err != nil || !present {
		return objectids.ProjectID{}, false, err
	}
	err = n.q.QueryRow(ctx, `SELECT guid FROM `+NumberMapTable+` WHERE kind = 'project' AND old_number = $1`, number).Scan(&project)
	switch {
	case isNoRows(err):
		return objectids.ProjectID{}, false, nil
	case err != nil:
		return objectids.ProjectID{}, false, fmt.Errorf("legacypgvector: read the project of an old number: %w", err)
	}
	return project, true, nil
}
