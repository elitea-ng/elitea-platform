import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { WikiSuggestedQuestions } from './WikiSuggestedQuestions';

describe('WikiSuggestedQuestions (issue 3994 L5)', () => {
  it('asks a question with one click', () => {
    const onAsk = vi.fn();
    render(<WikiSuggestedQuestions questions={['How are notes stored?', 'Explain NoteStore.']} onAsk={onAsk} />);
    expect(screen.getAllByTestId('wiki-suggested-question')).toHaveLength(2);
    fireEvent.click(screen.getByText('How are notes stored?'));
    expect(onAsk).toHaveBeenCalledWith('How are notes stored?');
  });

  it('renders nothing without questions', () => {
    const { container } = render(<WikiSuggestedQuestions questions={[]} onAsk={vi.fn()} />);
    expect(container).toBeEmptyDOMElement();
  });
});
