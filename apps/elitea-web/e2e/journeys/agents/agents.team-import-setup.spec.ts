/**
 * #4113 — the setup step of a team import.
 *
 * A team zip whose lead holds the implementer as a sub-agent, and whose
 * implementer holds a toolkit. The import dialog reads what the team needs
 * from the server: the delegation grant is listed with its tools, the approval
 * box starts empty, and the import without ticking it leaves the grant
 * pending: the result says so and where it is approved. Nothing in the file
 * approves it.
 *
 * Written, not run locally (the stack is CI's).
 */
import { test, expect } from '@playwright/test';
import JSZip from 'jszip';

import { BASE_URL } from '../../../playwright.config';
import { AUTOTEST_PREFIX, deleteAgent, readAgentList } from '../../fixtures/api';

function uniqueName(stem: string): string {
  return `${AUTOTEST_PREFIX}${stem}-${String(Date.now()).slice(-7)}`;
}

async function teamZip(lead: string, implementer: string, team: string): Promise<Buffer> {
  const zip = new JSZip();
  zip.file(
    'team.yaml',
    `schema: elitea.team/v1\nname: ${team}\nlead: agents/lead.agent.md\nmembers:\n  - agents/lead.agent.md\n  - agents/impl.agent.md\nsetup:\n  agents:\n    - agent: agents/impl.agent.md\n      risk_tier: medium\n`,
  );
  zip.file('agents/lead.agent.md', `---\nschema: elitea.agent/v1\nname: ${lead}\nnested_agents:\n  - name: ${implementer}\n---\nYou lead the team.\n`);
  zip.file('agents/impl.agent.md', `---\nschema: elitea.agent/v1\nname: ${implementer}\ntoolkits:\n  - toolkit: repo\n    type: github\n---\nYou implement.\n`);
  return zip.generateAsync({ type: 'nodebuffer' });
}

test('TEAM-SETUP-1: the grant is listed, the box starts empty, and an import that does not tick it leaves the grant pending', async ({ page, request }) => {
  const lead = uniqueName('lead');
  const implementer = uniqueName('impl');
  const team = uniqueName('team');
  const created: string[] = [];
  try {
    await page.goto(`${BASE_URL}/app/agents/teams`);
    await page.setInputFiles('[data-testid="agents-import-input"], [data-testid="teams-import-input"]', {
      name: 'team.zip',
      mimeType: 'application/zip',
      buffer: await teamZip(lead, implementer, team),
    });
    const dialog = page.getByTestId(/-import-dialog$/);
    await expect(dialog.getByTestId('agents-setup-delegation').or(dialog.getByTestId('teams-setup-delegation'))).toContainText(`${lead} may call ${implementer}`, { timeout: 20_000 });
    const box = dialog.getByRole('checkbox', { name: /delegation grants$/ });
    await expect(box).not.toBeChecked();
    await expect(dialog.getByTestId(/-setup-no-credential$/)).toBeVisible();

    const answered = page.waitForResponse((response) => response.url().includes('/team_import/') && response.request().method() === 'POST');
    await dialog.getByTestId(/-import-confirm$/).click();
    const response = await answered;
    expect(response.status(), await response.text()).toBe(201);
    expect((response.request().postDataJSON() as { setup?: { approve_delegations?: boolean } }).setup?.approve_delegations).toBe(false);
    const body = (await response.json()) as { setup?: { delegations?: { state: string }[] } };
    const states = (body.setup?.delegations ?? []).map((row) => row.state);
    expect(states).toHaveLength(1);
    expect(states).not.toContain('approved');
    await expect(dialog.getByTestId(/-setup-result$/)).toContainText('Review delegation');

    for (const name of [lead, implementer]) {
      const { rows } = await readAgentList(request, { query: name });
      const id = rows.find((row) => row.name === name)?.id;
      if (id !== undefined) created.push(String(id));
    }
  } finally {
    for (const id of created) await deleteAgent(request, id);
  }
});
