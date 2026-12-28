package repos

import (
	"context"
	"encoding/json"
	"fmt"
)

// The typed outcome of an agent run that the switch to GUIDs ended (ADR-0068,
// story 21, issue 4481).
//
// "elitea-migrate switch" cancels every open or paused run with cancel_reason
// platform_upgrade (shared 0431), because the frozen input of such a run holds
// numbers that nothing reads after the switch. As for a run cancelled at a cap
// or by a suspension, the durable outcome stays CANCELLED and only the
// presentation changes: the replay event is the terminal failure frame
// PLATFORM_UPGRADED, marked retryable, and the agent's response is an error with
// the same code and text, so the chat says why the run ended and that it can be
// started again. The messages of the chat are kept.

// UpgradeCancelReason is execution_jobs.cancel_reason of a run that the switch
// to GUIDs ended.
const UpgradeCancelReason = "platform_upgrade"

// UpgradeRunCode is the code of the frame and the response.
const UpgradeRunCode = "PLATFORM_UPGRADED"

// upgradeRunMessage is the caller-safe sentence. It names no number and no
// object; the web app shows its own translated text for the code.
const upgradeRunMessage = "The platform was upgraded while this run was open, so it ended. Start it again to continue."

// upgradeBrowserData is the replay event of a run that the switch ended.
func upgradeBrowserData() ([]byte, error) {
	return json.Marshal(struct {
		Code        string `json:"code"`
		SafeMessage string `json:"safe_message"`
		Retryable   bool   `json:"retryable"`
	}{Code: UpgradeRunCode, SafeMessage: upgradeRunMessage, Retryable: true})
}

// presentUpgradedAgentResponse marks the agent response of a run that the
// switch ended: streaming ends, and the response is an error with the code and
// text. A run with no response group left updates nothing.
func presentUpgradedAgentResponse(ctx context.Context, tx sqlExecutor, record outputRecord) error {
	if err := presentTypedCancelResponse(ctx, tx, record, upgradeRunMessage, UpgradeRunCode); err != nil {
		return fmt.Errorf("mark the agent response ended by the switch: %w", err)
	}
	return nil
}
