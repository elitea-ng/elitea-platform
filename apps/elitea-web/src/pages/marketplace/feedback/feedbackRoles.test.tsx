/**
 * The reviews of a listing, the hire step that picks a mode, the blocks of a
 * listing page and an opened welcome message take their spacing from the scale
 * and their colours from the theme roles (ADR-0062 stage 4).
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import type { MarketplaceFeedback, MarketplaceFeedbackItem } from '@/shared/api/generated/model';
import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';
import { rulesOf } from '@/test/rulesOf';

import { ModeStep } from '../hire/HireSteps';
import { AgentWelcomeMessage } from '../ui/AgentWelcomeMessage';
import { ListingBlock, ListingShell } from '../ui/ListingShell';

import { FeedbackItemCard } from './FeedbackItemCard';
import { FeedbackSummary } from './FeedbackSummary';

const styleOf = (element: Element | null | undefined): CSSStyleDeclaration => getComputedStyle(element as Element);
/** Read from the rule: jsdom does not give the sides of a `padding` or `margin` that is a `calc()`. */
const expectRule = (element: Element | null | undefined, rule: string): void => expect(rulesOf(element as Element)).toContain(rule);

const VERSION = '00000311-0000-4000-8001-000000000000';
const bucket = { version_id: null, version_name: '', rating_avg: 4, rating_count: 1, distribution: [0, 0, 0, 1, 0], report_count: 0 };
const signals = { day: '2026-11-15', active_hires: 12, hires_total: 15, dismissed: 3, dismissal_rate: 0.2, retention_cohort: 10, retention_30d: 0.8, upgrade_eligible: 5, upgrade_adoption: 0.6, live: false };
const feedback = { items: [], total: 0, versions: [], overall: bucket, signals: { listing: signals, versions: {} } } as unknown as MarketplaceFeedback;
const review = {
  id: '1',
  kind: 'review',
  version_id: VERSION,
  version_name: 'v2',
  rating: 4,
  body: 'Works well.',
  author: { kind: 'person', name: 'Reviewer Eleven' },
  state: 'visible',
  flagged: false,
  reply: { body: 'Thank you.', author: { kind: 'person', name: 'Publisher' }, created_at: '2026-11-11T09:00:00Z' },
  mine: false,
  created_at: '2026-11-10T09:00:00Z',
  updated_at: '2026-11-10T09:00:00Z',
} as unknown as MarketplaceFeedbackItem;

describe('the summary of reviews', () => {
  it('has the scale between its columns, its rows of stars and its figures', () => {
    renderWithTheme(<FeedbackSummary feedback={feedback} versionId="" />);
    const summary = screen.getByTestId('marketplace-feedback-summary');
    const row = screen.getByTestId('marketplace-feedback-stars-4');
    const signalsList = screen.getByTestId('marketplace-feedback-signals');
    expect(styleOf(summary).rowGap).toBe(spacingStep(3));
    expect(styleOf(summary).columnGap).toBe(spacingStep(6));
    expect(styleOf(screen.getByTestId('marketplace-feedback-rating').parentElement).gap).toBe(spacingStep(1));
    expect(styleOf(row.parentElement).gap).toBe(spacingStep(0.5));
    expect(styleOf(row).gap).toBe(spacingStep(1));
    expect(styleOf(signalsList).rowGap).toBe(spacingStep(1.5));
    expect(styleOf(signalsList).columnGap).toBe(spacingStep(3));
  });

  it('draws a share in the primary role and the stars in the text role', () => {
    renderWithTheme(<FeedbackSummary feedback={feedback} versionId="" />);
    const [stars, track] = Array.from(screen.getByTestId('marketplace-feedback-stars-4').children);
    expectRule(stars, 'color: var(--el-palette-role-text);');
    expectRule(track?.firstElementChild, 'background-color: var(--el-palette-role-primary);');
  });
});

describe('a review', () => {
  it('has the scale between its parts, under it, in its head and in its reply', () => {
    renderWithTheme(<FeedbackItemCard item={review} rights={{ canReply: false, canFlag: false, canModerate: false }} busy={false} onAction={vi.fn()} />);
    const card = screen.getByTestId('marketplace-feedback-item-1');
    const head = screen.getByTestId('marketplace-feedback-item-rating-1').parentElement;
    const reply = screen.getByTestId('marketplace-feedback-reply-1');
    expect(styleOf(card).gap).toBe(spacingStep(1));
    expect(styleOf(card).paddingBottom).toBe(spacingStep(2));
    expect(styleOf(head).rowGap).toBe(spacingStep(1));
    expect(styleOf(head).columnGap).toBe(spacingStep(1.5));
    expect(styleOf(reply).gap).toBe(spacingStep(0.5));
    expect(styleOf(reply).paddingLeft).toBe(spacingStep(1.5));
  });
});

describe('the step that picks how to hire', () => {
  it('sets the help under each choice in by the width of the radio, and under it from the scale', () => {
    renderWithTheme(<ModeStep value="install" onChange={vi.fn()} />);
    const help = screen.getByText('You get an editable copy. It remembers the version it came from.');
    expectRule(help, 'margin-left: 2rem;');
    expectRule(help, `margin-top: ${spacingStep(-0.5)};`);
  });
});

describe('a listing page', () => {
  it('has the scale in its header, between its actions and inside a block', () => {
    renderWithTheme(
      <ListingShell name="Invoice checker" iconUrl={undefined} version={undefined} actions={<button type="button">Hire</button>}>
        <ListingBlock id="about" title="About">
          <p>Checks totals.</p>
        </ListingBlock>
      </ListingShell>,
    );
    expect(styleOf(screen.getByRole('banner')).gap).toBe(spacingStep(2));
    expect(styleOf(screen.getByRole('button', { name: 'Hire' }).parentElement).gap).toBe(spacingStep(1.5));
    expect(styleOf(screen.getByRole('region', { name: 'About' })).gap).toBe(spacingStep(1.5));
  });
});

describe('an opened welcome message', () => {
  it('keeps its text in the text role', async () => {
    // jsdom lays nothing out, so a clamp never cuts: the text is made taller than its box, as a long message is.
    vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockReturnValue(400);
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(160);
    try {
      renderWithTheme(<AgentWelcomeMessage welcome_message="Hello, I check invoices." />);
      await userEvent.setup().click(await screen.findByTestId('agent-welcome-message-show-more'));
      expect(screen.getByTestId('agent-welcome-message-show-more')).toHaveTextContent('Show less');
    } finally {
      vi.restoreAllMocks();
    }
    expect(styleOf(screen.getByText('Welcome Message').parentElement).gap).toBe(spacingStep(1.5));
    expectRule(screen.getByTestId('agent-welcome-message-text'), 'color: var(--el-palette-role-text);');
  });
});
