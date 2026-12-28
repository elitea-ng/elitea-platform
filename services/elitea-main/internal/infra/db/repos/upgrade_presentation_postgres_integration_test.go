package repos

// A run that the switch to GUIDs ended is read as a typed cancel and the
// column accepts its reason (shared 0431, ADR-0068 story 21, issue 4481),
// against a REAL migrated database. Requires ELITEA_TEST_DATABASE_URL; every
// test skips without it.

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestUpgradePresentation_TheSwitchCancelIsATypedCancel(t *testing.T) {
	_, pool := newSuspensionRepo(t)
	seedAgentRun(t, pool, "upgrade-a", 1, 51)
	if _, err := pool.Exec(t.Context(), `UPDATE elitea_runtime.execution_jobs
SET desired_state = 'CANCELLED', cancel_reason = $1 WHERE execution_id = 'upgrade-a'`, UpgradeCancelReason); err != nil {
		t.Fatalf("the column refuses the reason of the switch: %v", err)
	}
	var upgraded bool
	var browser []byte
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		cancel, err := readMainCancel(t.Context(), pgxExecutor{queryer: tx}, "upgrade-a", 1)
		if err != nil {
			return err
		}
		upgraded = cancel.upgraded && cancel.typed()
		browser, err = cancel.browserData(t.Context(), pgxExecutor{queryer: tx})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !upgraded {
		t.Fatal("the cancel of the switch was not read as typed")
	}
	var event struct {
		Code      string `json:"code"`
		Retryable bool   `json:"retryable"`
	}
	if err := json.Unmarshal(browser, &event); err != nil || event.Code != UpgradeRunCode || !event.Retryable {
		t.Fatalf("browser data = %s, %v", browser, err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE elitea_runtime.execution_jobs SET cancel_reason = 'no_such_reason' WHERE execution_id = 'upgrade-a'`); err == nil {
		t.Fatal("the column accepts a reason that nothing names")
	}
}
