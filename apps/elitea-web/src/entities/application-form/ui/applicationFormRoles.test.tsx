/** The parts of an agent's or a pipeline's configuration take the space between them from the scale (ADR-0062 stage 4). */
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithTheme, spacingStep } from '@/shared/ui/lib/testTheme';

import { ApplicationConfigurationLayout } from './ApplicationConfigurationLayout';

const PARTS = ['tools', 'conversationStarters', 'advanceSettings', 'editorNotes', 'information'] as const;
const slot = (part: (typeof PARTS)[number]): React.JSX.Element => <div data-testid={part} />;

function spaceAbove(isChatView: boolean): Record<string, string> {
  renderWithTheme(
    <ApplicationConfigurationLayout
      viewMode="Owner"
      isChatView={isChatView}
      tools={slot('tools')}
      conversationStarters={slot('conversationStarters')}
      advanceSettings={slot('advanceSettings')}
      editorNotes={slot('editorNotes')}
      information={slot('information')}
    />,
  );
  return Object.fromEntries(PARTS.map((part) => [part, getComputedStyle(screen.getByTestId(part).parentElement as Element).marginTop]));
}

const twoSteps = Object.fromEntries(PARTS.map((part) => [part, spacingStep(2)]));

describe('ApplicationConfigurationLayout', () => {
  it('has two steps of the scale above each part', () => {
    expect(spaceAbove(false)).toEqual(twoSteps);
  });

  it('has no space above the tools in the chat', () => {
    expect(spaceAbove(true)).toEqual({ ...twoSteps, tools: spacingStep(0) });
  });
});
