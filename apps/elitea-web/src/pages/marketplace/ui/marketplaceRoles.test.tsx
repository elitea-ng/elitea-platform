/**
 * The parts of a Marketplace listing take their spacing from the scale, and their
 * colours from the theme roles (ADR-0062 stage 4): the conversation starters, the
 * welcome message, the description, the bar of active filters and the frame of a
 * listing page.
 */
import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { filtersFromSearch } from '../filters';

import { AgentConversationStarters } from './AgentConversationStarters';
import { AgentDescription } from './AgentDescription';
import { AgentWelcomeMessage } from './AgentWelcomeMessage';
import { ListingShell } from './ListingShell';
import { MarketplaceSummaryBar } from './MarketplaceSummaryBar';

const styleOf = (element: Element | null | undefined): CSSStyleDeclaration => getComputedStyle(element as Element);
/** Read from the rule: jsdom does not give the sides of a `padding` that is a `calc()`. */
const expectRule = (element: Element | null | undefined, rule: string): void => expect(rulesOf(element as Element)).toContain(rule);

describe('the conversation starters', () => {
  it('have the scale between the title and the list, between the starters and inside each', () => {
    renderWithTheme(<AgentConversationStarters conversation_starters={['Summarise the release', 'List the open bugs']} />);
    const item = screen.getByText('Summarise the release').parentElement;
    expect(styleOf(screen.getByText('CONVERSATION STARTERS').parentElement).gap).toBe(spacingStep(1.5));
    expect(styleOf(item?.parentElement).gap).toBe(spacingStep(1));
    expect(styleOf(item).paddingTop).toBe(spacingStep(1.5));
    expect(styleOf(item).paddingLeft).toBe(spacingStep(2));
  });

  it('lie on the page colour of the theme', () => {
    renderWithTheme(<AgentConversationStarters conversation_starters={['Summarise the release']} />);
    expectRule(screen.getByText('Summarise the release').parentElement, 'background-color: var(--el-palette-role-bg);');
  });
});

describe('the welcome message', () => {
  it('has the scale under its title and the text in the text role', () => {
    renderWithTheme(<AgentWelcomeMessage welcome_message="Hello, I check invoices." />);
    expect(styleOf(screen.getByText('Welcome Message').parentElement).gap).toBe(spacingStep(1.5));
    expectRule(screen.getByTestId('agent-welcome-message-text'), 'color: var(--el-palette-role-text);');
  });
});

describe('the description of an agent', () => {
  it('has the scale between the text and its button', () => {
    renderWithTheme(<AgentDescription description="Checks the totals of an invoice." isSmallHeight={false} />);
    expect(styleOf(screen.getByTestId('agent-modal-description').parentElement).gap).toBe(spacingStep(0.5));
  });
});

describe('the bar of active filters', () => {
  it('has the scale around it, between its parts and between its chips', () => {
    renderWithTheme(
      <MarketplaceSummaryBar summary="3 agents" filters={filtersFromSearch({ tag: 'sql' })} onChange={vi.fn()} onClearAll={vi.fn()} />,
    );
    const bar = screen.getByTestId('marketplace-summary-bar');
    expect(styleOf(bar).gap).toBe(spacingStep(1.5));
    expectRule(bar, `padding-block: ${spacingStep(1)};`);
    expect(styleOf(screen.getByTestId('marketplace-clear-all').parentElement).gap).toBe(spacingStep(1));
  });
});

describe('the frame of a listing page', () => {
  it('has the scale around the page, between its parts and beside its name', () => {
    renderWithTheme(
      <ListingShell name="Invoice checker" iconUrl={undefined} version="1.2.0" actions={null}>
        <p>Body</p>
      </ListingShell>,
    );
    const page = screen.getByTestId('marketplace-listing');
    expect(styleOf(page).gap).toBe(spacingStep(3));
    expectRule(page, `padding: ${spacingStep(3)};`);
    expect(styleOf(screen.getByTestId('marketplace-listing-name').parentElement).gap).toBe(spacingStep(1.5));
  });
});
