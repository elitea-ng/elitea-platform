import { describe, expect, it } from 'vitest';

import type { AdminConfigSection } from './api/adminConfigurationApi';
import { secretHostsOff } from './sectionSaveKinds';

const section = { id: 'default_secrets' } as AdminConfigSection;

describe('secretHostsOff', () => {
  it('is true only when the requirement goes from on to off', () => {
    expect(secretHostsOff(section, { require_secret_hosts: true }, { require_secret_hosts: false })).toBe(true);
    expect(secretHostsOff(section, { require_secret_hosts: false }, { require_secret_hosts: true })).toBe(false);
    expect(secretHostsOff(section, { require_secret_hosts: true }, { require_secret_hosts: true })).toBe(false);
    expect(secretHostsOff(section, { require_secret_hosts: false }, { require_secret_hosts: false })).toBe(false);
  });

  it('is false when the key is not in the save or not stored', () => {
    expect(secretHostsOff(section, { require_secret_hosts: true }, { ignore_default_secret_api: true })).toBe(false);
    expect(secretHostsOff(section, undefined, { require_secret_hosts: false })).toBe(false);
    expect(secretHostsOff(section, {}, { require_secret_hosts: false })).toBe(false);
  });

  it('counts a stored value that is not a boolean as on, as the server does', () => {
    expect(secretHostsOff(section, { require_secret_hosts: 'yes' }, { require_secret_hosts: false })).toBe(true);
  });

  it('is false for another section', () => {
    const other = { id: 'maintenance' } as AdminConfigSection;
    expect(secretHostsOff(other, { require_secret_hosts: true }, { require_secret_hosts: false })).toBe(false);
  });
});
