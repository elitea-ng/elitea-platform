import { describe, expect, it, vi } from 'vitest';

import { createCreatedParticipantChannel } from './createdParticipantChannel';

describe('createdParticipantChannel (issues 3361, 3395)', () => {
  it('delivers a created entity to the registered chat and reports that it did', () => {
    const channel = createCreatedParticipantChannel();
    const handler = vi.fn();
    channel.register(handler);
    expect(channel.deliver({ participantType: 'application', id: 7 })).toBe(true);
    expect(handler).toHaveBeenCalledWith({ participantType: 'application', id: 7 });
  });

  it('reports false when no chat is listening, and after the chat unregisters', () => {
    const channel = createCreatedParticipantChannel();
    expect(channel.deliver({ id: 1 })).toBe(false);
    const handler = vi.fn();
    const unregister = channel.register(handler);
    unregister();
    expect(channel.deliver({ id: 1 })).toBe(false);
    expect(handler).not.toHaveBeenCalled();
  });

  it('keeps a newer registration when an older one unregisters late', () => {
    const channel = createCreatedParticipantChannel();
    const older = vi.fn();
    const newer = vi.fn();
    const unregisterOlder = channel.register(older);
    channel.register(newer);
    unregisterOlder();
    expect(channel.deliver({ id: 2 })).toBe(true);
    expect(newer).toHaveBeenCalledTimes(1);
    expect(older).not.toHaveBeenCalled();
  });

  it('falls back to the older registration when the newer one unregisters first', () => {
    const channel = createCreatedParticipantChannel();
    const older = vi.fn();
    const newer = vi.fn();
    channel.register(older);
    const unregisterNewer = channel.register(newer);
    unregisterNewer();
    expect(channel.deliver({ id: 3 })).toBe(true);
    expect(older).toHaveBeenCalledWith({ id: 3 });
    expect(newer).not.toHaveBeenCalled();
  });
});
