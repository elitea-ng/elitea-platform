/**
 * The state of the "Back up" dialog (issue 3920): which categories are ticked and the
 * passphrase. What may be ticked comes from the server (`getProjectBackupOptions`);
 * this hook only keeps the choice and says whether it can be sent.
 */
import { useState } from 'react';

import type { BackupCategoryId, BackupCategoryOption, CreateProjectBackupRequest, ProjectBackupOptionsOutput } from '@/shared/api/generated/model';

import { passphraseProblem, type PassphraseProblem } from './passphrase';

export interface CreateBackupForm {
  readonly selected: ReadonlySet<BackupCategoryId>;
  readonly toggle: (category: BackupCategoryId) => void;
  readonly passphrase: string;
  readonly setPassphrase: (value: string) => void;
  readonly confirmation: string;
  readonly setConfirmation: (value: string) => void;
  readonly passphraseRequired: boolean;
  readonly passphraseRecommended: boolean;
  readonly problem: PassphraseProblem | 'required' | undefined;
  readonly canSubmit: boolean;
  readonly request: () => CreateProjectBackupRequest;
}

/**
 * A category with that reason is offered: the person is asked for a passphrase
 * as soon as they tick it. Every other reason is a closed door.
 */
export function isChoosable(option: BackupCategoryOption): boolean {
  return option.available || option.unavailable_reason === 'passphrase_required';
}

function initialSelection(options: ProjectBackupOptionsOutput): ReadonlySet<BackupCategoryId> {
  const chosen = options.categories.filter((option) => isChoosable(option) && option.selected_by_default).map((option) => option.category);
  return new Set<BackupCategoryId>(['definitions', ...chosen]);
}

export function useCreateBackupForm(options: ProjectBackupOptionsOutput): CreateBackupForm {
  const [selected, setSelected] = useState<ReadonlySet<BackupCategoryId>>(() => initialSelection(options));
  const [passphrase, setPassphrase] = useState('');
  const [confirmation, setConfirmation] = useState('');
  const chosen = options.categories.filter((option) => selected.has(option.category));
  const passphraseRequired = chosen.some((option) => option.requires_passphrase);
  const passphraseRecommended = chosen.some((option) => option.recommend_passphrase === true);
  const minLength = options.passphrase.min_length;
  const typed = passphraseProblem(passphrase, confirmation, minLength);
  const problem = typed ?? (passphraseRequired && passphrase === '' ? 'required' : undefined);

  const toggle = (category: BackupCategoryId): void => {
    if (category === 'definitions') return;
    setSelected((current) => {
      const next = new Set(current);
      if (next.has(category)) next.delete(category);
      else next.add(category);
      return next;
    });
  };
  const request = (): CreateProjectBackupRequest => ({
    categories: [...selected],
    ...(passphrase === '' ? {} : { passphrase }),
  });
  return {
    selected,
    toggle,
    passphrase,
    setPassphrase,
    confirmation,
    setConfirmation,
    passphraseRequired,
    passphraseRecommended,
    problem,
    // An untouched confirmation is a problem only once a passphrase is typed (`passphraseProblem`).
    canSubmit: problem === undefined,
    request,
  };
}
