import { describe, expect, it } from 'vitest';

import { EliteaApiError } from '@/shared/api/generated/mutator';

import { percentDone } from './backupState';
import { cannotRestoreText, leftOutText, objectTypeLabel, unavailableText } from './categories';
import { codedFaultText, faultCodeOf, faultText } from './faults';
import { passphraseProblem } from './passphrase';
import { formatBytes } from './size';

function refused(status: number, body: unknown): EliteaApiError {
  return new EliteaApiError({ kind: 'http', status, body, headers: new Headers() } as never);
}

describe('passphraseProblem', () => {
  it('counts characters, not bytes, and asks for the same text twice', () => {
    expect(passphraseProblem('', '', 14)).toBeUndefined();
    expect(passphraseProblem('short', 'short', 14)).toBe('short');
    // 14 characters that are 28 bytes are long enough.
    expect(passphraseProblem('ééééééééééééééé', 'ééééééééééééééé', 14)).toBeUndefined();
    expect(passphraseProblem('a passphrase long enough', 'a passphrase long enougH', 14)).toBe('mismatch');
    expect(passphraseProblem('a passphrase long enough', '', 14)).toBe('mismatch');
  });
});

describe('faults', () => {
  it('has a sentence for every code of the server, and none for an unknown one', () => {
    const codes = [
      'backup.in_progress', 'backup.limit_reached', 'backup.category_unavailable', 'backup.passphrase_required',
      'backup.passphrase_too_weak', 'backup.passphrase_wrong', 'backup.too_many_attempts', 'backup.archive_unreadable',
      'backup.archive_unsupported_version', 'backup.archive_limits_exceeded', 'backup.preview_not_found',
      'backup.project_create_not_allowed', 'backup.audit_unavailable', 'backup.not_found', 'backup.not_ready',
      'backup.running', 'backup.restore_too_late', 'backup.failed', 'backup.restore_failed', 'backup.scan_failed',
      'backup.storage_unavailable',
    ];
    for (const code of codes) expect(codedFaultText(code), code).toBeTypeOf('string');
    expect(codedFaultText('backup.something_new')).toBeUndefined();
  });

  it('prefers the sentence of the code, then the server sentence, then the fallback', () => {
    expect(faultText(refused(409, { code: 'backup.in_progress', error: 'English' }), 'fb')).toMatch(/already running/);
    expect(faultText(refused(409, { code: 'backup.new_code', error: 'The server said this.' }), 'fb')).toBe('The server said this.');
    expect(faultText(refused(500, ''), 'fb')).toBe('fb');
    expect(faultText(new Error('network'), 'fb')).toBe('fb');
    expect(faultCodeOf(refused(409, { code: 'backup.running' }))).toBe('backup.running');
    expect(faultCodeOf(new Error('x'))).toBeUndefined();
  });
});

describe('words', () => {
  it('says why a category is closed, for every reason of the contract', () => {
    for (const reason of ['setting_off', 'permission_missing', 'passphrase_required', 'not_in_archive', 'not_yet_available', 'target_rule', 'directory_managed', 'setting_unreadable'] as const) {
      expect(unavailableText(reason).length, reason).toBeGreaterThan(10);
    }
    expect(unavailableText(undefined)).toBe('This cannot be chosen now.');
  });

  it('prints an object type this build does not know as the server wrote it', () => {
    expect(objectTypeLabel('agent')).toBe('Agents');
    expect(objectTypeLabel('legal_holds')).toBe('legal holds');
    expect(cannotRestoreText('person_not_found', 3)).toContain('3');
  });

  it('formats a size and a share', () => {
    expect(formatBytes(0)).toBe('0 B');
    expect(formatBytes(12_400_000)).toBe('11.8 MB');
    expect(formatBytes(null)).toBe('');
    expect(percentDone({ done: 30, total: 60 })).toBe(50);
    expect(percentDone({ done: 90, total: 60 })).toBe(100);
    expect(percentDone({ total: 0, done: 0 })).toBeUndefined();
    expect(percentDone(undefined)).toBeUndefined();
  });
});

describe('texts with a count', () => {
  it('say one and many in their own forms', () => {
    expect(leftOutText('private_chats_of_others', 1)).toBe('1 private chat of another member was left out.');
    expect(leftOutText('private_chats_of_others', 3)).toBe('3 private chats of other members were left out.');
    expect(cannotRestoreText('secret_exists', 1)).toMatch(/^1 is kept as it is/);
    expect(cannotRestoreText('secret_exists', 2)).toMatch(/^2 are kept as they are/);
  });
});
