/**
 * WikiEmptyState: the two empty states are different, and that is the whole test.
 *
 * "This project has generated no wikis" and "this bucket has wikis and none is
 * yours" are the same blank screen to a user and completely different problems.
 * The second is usually a repository or branch that does not match what was
 * generated — something the user can fix — so the screen has to say so.
 *
 * Collapsing them is the easy refactor and the one that makes the feature
 * undiagnosable, which is why it is asserted rather than left to review.
 */
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { renderWithProviders } from '../__tests__/testUtils';
import { WikiEmptyState } from './WikiEmptyState';

describe('WikiEmptyState', () => {
  it('says the project has generated nothing when the bucket is empty', () => {
    renderWithProviders(<WikiEmptyState otherWikisExist={false} />);
    expect(screen.getByText(/no wiki has been generated for this project/i)).toBeInTheDocument();
  });

  it('says the repository does not match when the bucket holds other wikis', () => {
    // The discriminating case: same empty list, different cause, different text.
    renderWithProviders(<WikiEmptyState otherWikisExist />);
    expect(screen.getByText(/check the repository and branch/i)).toBeInTheDocument();
  });
});
