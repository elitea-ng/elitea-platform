/**
 * The proposals of agents take their spacing from the scale (ADR-0062 stage
 * 4): the inbox, the review dialog with its tools and memory, the card under
 * an answer in the chat, and the Copy to project dialog.
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { spacingStep } from '@/shared/ui/lib/testTheme';
import { renderWithQueryAndTheme as renderWithProviders } from '@/test/renderWithQueryAndTheme';
import { server } from '@/test/setup';

import { proposalFixture } from '../__tests__/fixtures';
import { CopyToProjectButton } from './CopyToProjectButton';
import { ProposalCards } from './ProposalCards';
import { ProposalReviewDialog } from './ProposalReviewDialog';
import { ProposalsInboxButton } from './ProposalsInboxButton';

const BASE = '/api/v2';
const LIST = `${BASE}/elitea_core/agent_proposals/prompt_lib/:projectId`;
const PROJECT = '00000001-0000-4000-8001-000000000000';
const PROPOSAL_ID = '00000005-0000-4000-8001-000000000000';

const parentOf = (element: HTMLElement): HTMLElement => element.parentElement as HTMLElement;
const gapOf = (element: HTMLElement): string => getComputedStyle(element).gap;

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('the inbox of proposed agents', () => {
  it('has a step and a half between its rows, and between the text and the button of a row', async () => {
    server.use(http.get(LIST, () => HttpResponse.json({ rows: [proposalFixture()], total: 1 })));
    renderWithProviders(<ProposalsInboxButton projectId={PROJECT} />);
    await userEvent.click(await screen.findByTestId('agent-proposals-inbox'));
    const row = screen.getByTestId(`agent-proposal-row-${PROPOSAL_ID}`);
    expect(gapOf(row)).toBe(spacingStep(1.5));
    expect(gapOf(parentOf(row))).toBe(spacingStep(1.5));
  });
});

describe('the review of a proposed agent', () => {
  beforeEach(() => {
    renderWithProviders(<ProposalReviewDialog projectId={PROJECT} proposal={proposalFixture()} onClose={() => undefined} />);
  });

  it('has two steps between its parts', () => {
    expect(gapOf(parentOf(screen.getByTestId('agent-proposal-rationale')))).toBe(spacingStep(2));
  });

  it('has half a step between the tools and one step between a tool and its category', () => {
    expect(gapOf(screen.getByTestId('agent-proposal-tools'))).toBe(spacingStep(0.5));
    expect(gapOf(screen.getByTestId('agent-proposal-tool-github/read_file'))).toBe(spacingStep(1));
  });

  it('has half a step between the notes of the memory', () => {
    expect(gapOf(screen.getByTestId('agent-proposal-seeds'))).toBe(spacingStep(0.5));
  });
});

describe('the card of a proposal under an answer', () => {
  it('has one step above, below and between its parts, and a step and a half beside and after it', async () => {
    server.use(http.get(`${LIST}/:proposalId`, () => HttpResponse.json(proposalFixture())));
    const call = {
      id: 'call-1',
      name: 'propose_agent',
      status: 'complete',
      toolOutputs: JSON.stringify({ status: 'proposed', proposal_id: PROPOSAL_ID, message: '' }),
    };
    renderWithProviders(<ProposalCards toolActions={[call]} projectId={PROJECT} agentName="Mira" useStepBody={() => undefined} />);
    const card = getComputedStyle(await screen.findByTestId(`agent-proposal-card-${PROPOSAL_ID}`));
    expect(card.gap).toBe(spacingStep(1));
    expect([card.paddingTop, card.paddingBottom]).toEqual([spacingStep(1), spacingStep(1)]);
    expect([card.paddingLeft, card.paddingRight]).toEqual([spacingStep(1.5), spacingStep(1.5)]);
    expect(card.marginBottom).toBe(spacingStep(1.5));
  });
});

describe('the Copy to project dialog', () => {
  it('has a step and a half between its parts', async () => {
    server.use(
      http.get(`${BASE}/elitea_core/agent_memory/prompt_lib/:projectId/:applicationId`, () =>
        HttpResponse.json({ rows: [], total: 0, people: [], can_manage: true, can_delete: true, can_approve: true, opted_out: false }),
      ),
    );
    renderWithProviders(
      <CopyToProjectButton
        projectId={PROJECT}
        applicationId={'00000041-0000-4000-8001-000000000000'}
        agentName="Mira"
        projects={[{ id: '00000009-0000-4000-8001-000000000000', name: 'Team' }]}
      />,
    );
    await userEvent.click(screen.getByTestId('agent-copy-to-project'));
    expect(gapOf(parentOf(await screen.findByTestId('agent-copy-no-memory')))).toBe(spacingStep(1.5));
  });
});
