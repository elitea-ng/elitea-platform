/**
 * The "wait for CI" round trip (ADR-0045 Amendment 1, story C3, issue 4122): an agent run that calls `wait_for_ci`
 * parks on a ledger card of kind `external_condition`; the person sees "Waiting for CI on #123 (0123abc) · last
 * checked … · 3 of 18 checks running" with Stop, Check now and Continue now; Continue now resumes the run and the
 * answer says "Continued by … before CI finished".
 *
 * NOT RUNNABLE YET, and said so rather than faked: the chat-stream stack has no fake condition. `wait_for_ci` needs a
 * GitHub toolkit whose pull request and check runs a fake GitHub (the way `deploy/ado-mock` fakes Azure DevOps)
 * serves, and the mock model has to script the call (`[[mock:call_tool wait_for_ci {...}]]`). Neither exists in
 * `docker-compose.e2e-*.yml`, and a journey that stubbed the card in the browser would prove the unit tests again, not
 * the loop. When the fake GitHub lands, remove the `fixme` and drive the steps below; the unit suite
 * (`ApplicationAnswer.externalWait.test.tsx`) already pins the card states, the routes and the live event.
 *
 * What the journey must assert when it runs (the loop a unit test cannot cover):
 *  1. the card shows Stop, Check now and Continue now and NO generic Approve / Reject / Continue button;
 *  2. a poll of the fake CI updates the counts on the open card with no reload (`agent_external_wait_updated`);
 *  3. Continue now answers 200 from `POST …/external-waits/{wait_id}/continue`, the card leaves with
 *     `agent_hitl_resolved`, and the stored answer carries `meta.external_wait_resumes` with `resumed_early`;
 *  4. a second Check now inside the throttle answers 429 and the button shows "You can check again in N s".
 */
import { expect, test } from '@playwright/test';

test.fixme(true, 'no fake GitHub condition on the chat-stream stack (see the header)');

test.describe('wait for CI', () => {
  test('parks on a waiting card, continues early and says so in the answer', async ({ page }) => {
    await page.goto('/');
    await expect(page.getByTestId('chat-external-wait-card')).toBeVisible();
    await expect(page.getByTestId('chat-external-wait-stop')).toBeVisible();
    await expect(page.getByTestId('chat-external-wait-check')).toBeVisible();
    await page.getByTestId('chat-external-wait-continue').click();
    await expect(page.getByTestId('chat-external-wait-card')).toBeHidden();
    await expect(page.getByTestId('chat-message-external-wait-resume')).toHaveAttribute('data-status', 'resumed_early');
  });
});
