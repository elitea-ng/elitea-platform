import { describe, expect, it } from 'vitest';

import { VersionWriteRequest } from '@/shared/api/generated/model/versionWriteRequest.zod';

import { areAvatarPacksEqual, avatarPackDraftOf, avatarPackWriteField, withAvatarSlot } from './avatarPackDraft';

/*
 * Issue 4110: an agent whose still is a drawn default (`default:owl`, what a
 * blueprint import and a hired sub-agent store) was unsaveable. The draft
 * holds that still as `defaultAvatar` beside empty `slots`, and the write
 * dropped it, so every save sent `{"schema":…,"slots":{}}` and the server
 * refused it with "the avatar pack needs a still".
 */
describe('a drawn default still (issue 4110)', () => {
  const media = (ext: string) => `/api/v2/agent_media/00000009-0000-4000-8001-000000000000/${'ab'.repeat(32)}.${ext}`;
  const stored = { schema: 'elitea.avatar_pack/v1', slots: { still: { url: 'default:owl' } } };

  it('forwards the default still on an untouched save, in a shape the schema accepts', () => {
    const field = avatarPackWriteField(stored, avatarPackDraftOf(stored));
    expect(field.avatar_pack).toEqual({ schema: 'elitea.avatar_pack/v1', slots: { still: { url: 'default:owl' } } });
    expect(VersionWriteRequest.parse({ name: 'v', ...field }).avatar_pack?.slots.still.url).toBe('default:owl');
  });

  it('forwards it when the draft was never touched', () => {
    expect(avatarPackWriteField(stored, undefined).avatar_pack?.slots.still?.url).toBe('default:owl');
  });

  it('replaces the default with an uploaded still', () => {
    const draft = withAvatarSlot(avatarPackDraftOf(stored), 'still', { url: media('png') });
    expect(draft?.defaultAvatar).toBeUndefined();
    expect(avatarPackWriteField(stored, draft).avatar_pack).toEqual({
      schema: 'elitea.avatar_pack/v1',
      slots: { still: { url: media('png') } },
    });
  });

  it('keeps the default still beside a state slot', () => {
    const draft = withAvatarSlot(avatarPackDraftOf(stored), 'idle', { url: media('webp') });
    expect(avatarPackWriteField(stored, draft).avatar_pack?.slots).toEqual({
      still: { url: 'default:owl' },
      idle: { url: media('webp') },
    });
  });

  it('tells two different defaults apart', () => {
    const fox = avatarPackDraftOf({ schema: 'elitea.avatar_pack/v1', slots: { still: { url: 'default:fox' } } });
    expect(areAvatarPacksEqual(avatarPackDraftOf(stored), fox)).toBe(false);
    expect(areAvatarPacksEqual(avatarPackDraftOf(stored), avatarPackDraftOf(stored))).toBe(true);
  });
});
