import { fireEvent, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { SubAgentAccordion } from './SubAgentAccordion';

const summary = () => screen.getByTestId('chat-answer-nested-agent-accordion-summary-Sub');

describe('SubAgentAccordion (reference parity)', () => {
  it('is collapsed by default and shows the breadcrumb label', () => {
    renderWithTheme(<SubAgentAccordion name="Sub" label="Parent (2) ▸ Sub"><span>child</span></SubAgentAccordion>);
    expect(summary().textContent).toContain('Parent (2) ▸ Sub');
    expect(summary().getAttribute('aria-expanded')).toBe('false');
    expect(screen.queryByText('child')).toBeNull();
  });

  it('opens on demand, and `defaultExpanded` opens it initially', () => {
    renderWithTheme(<SubAgentAccordion name="Sub" defaultExpanded><span>child</span></SubAgentAccordion>);
    expect(screen.getByText('child')).toBeTruthy();
    fireEvent.click(summary());
    expect(summary().getAttribute('aria-expanded')).toBe('false');
  });

  it('shows a spinner only while running and not paused', () => {
    const { rerender } = renderWithTheme(<SubAgentAccordion name="Sub" running />);
    expect(summary().querySelector('.MuiCircularProgress-root')).not.toBeNull();
    rerender(<SubAgentAccordion name="Sub" running paused />);
    expect(summary().querySelector('.MuiCircularProgress-root')).toBeNull();
  });

  it('has no italic "Paused — awaiting resume" text', () => {
    renderWithTheme(<SubAgentAccordion name="Sub" paused defaultExpanded><span>child</span></SubAgentAccordion>);
    expect(screen.queryByText(/awaiting resume/i)).toBeNull();
  });

  it('aligns delegation prefix, summary pill, and kind label on a single centered row with zero h2 heading margin', () => {
    const { container } = renderWithTheme(
      <>
        <SubAgentAccordion name="gold_js_calc" delegationMode="subagent" />
        <SubAgentAccordion name="w5fu-mcp-analyst" agentType="application" />
      </>,
    );

    const spawned = screen.getByText('Spawned');
    const jsSummary = screen.getByTestId('chat-answer-nested-agent-accordion-summary-gold_js_calc');
    const subagentKind = screen.getByText('Subagent');
    expect(jsSummary.textContent).not.toContain('Spawned');
    expect(jsSummary.textContent).toContain('gold_js_calc');

    const jsRow = spawned.parentElement;
    expect(jsRow).toBeTruthy();
    expect(subagentKind.parentElement).toBe(jsRow);
    expect(jsSummary.parentElement?.parentElement).toBe(jsRow);
    expect(jsRow?.parentElement?.tagName).toBe('H2');
    expect(window.getComputedStyle(jsRow!).display).toBe('flex');
    expect(window.getComputedStyle(jsRow!).alignItems).toBe('center');

    const calledSaved = screen.getByText('Called saved');
    const analystSummary = screen.getByTestId('chat-answer-nested-agent-accordion-summary-w5fu-mcp-analyst');
    const savedKind = screen.getByText('Saved Agent');
    expect(analystSummary.textContent).not.toContain('Called saved');
    expect(analystSummary.textContent).toContain('w5fu-mcp-analyst');

    const analystRow = calledSaved.parentElement;
    expect(analystRow).toBeTruthy();
    expect(savedKind.parentElement).toBe(analystRow);
    expect(analystSummary.parentElement?.parentElement).toBe(analystRow);
    expect(analystRow?.parentElement?.tagName).toBe('H2');

    const headings = container.querySelectorAll('.MuiAccordion-heading');
    expect(headings.length).toBe(2);
    for (const heading of headings) {
      const style = window.getComputedStyle(heading);
      expect(style.marginTop).toBe('0px');
      expect(style.marginBottom).toBe('0px');
    }
  });
});
