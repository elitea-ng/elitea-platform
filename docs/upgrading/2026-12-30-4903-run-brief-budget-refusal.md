# The run brief stops asking when the budget is used up

Applies to: operators of installations that use unattended runs.

## What changes

When the model call that writes a run brief is refused because the project's or the member's budget is used up (HTTP 402), the brief is saved as failed after that one call. Before, the call was repeated up to three times. The refusal of one call whose estimate did not fit the remaining budget, and a refusal by the model provider itself (`error.scope: "provider"`), keep the three attempts.

## Note

A brief that is saved as failed stays failed: raising the budget later does not write a brief for that chain. New chains get a brief as usual. The run itself is not affected.

A refusal by the model provider is no longer reported as a budget of this platform by the callers that name the budget (pipeline runs, evaluations, monitoring runs); they report a plain failure instead.
