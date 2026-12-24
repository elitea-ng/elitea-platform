import { describe, expect, it } from 'vitest';

import { profileAvatarColor } from './avatarColor';

/** Hue, saturation and lightness of the `hsl()` colour of a name. */
const parts = (name: string) => /^hsl\((-?\d+), (\d+)%, (\d+)%\)$/.exec(profileAvatarColor(name))?.slice(1).map(Number);

describe('profileAvatarColor', () => {
  it('gives the colours the profile page has shown so far', () => {
    expect(parts('Ada Lovelace')).toEqual([-53, 50, 40]);
    expect(parts('')).toEqual([0, 50, 40]);
  });

  it('gives the same name the same colour, and another name another one', () => {
    expect(profileAvatarColor('Alice')).toBe(profileAvatarColor('Alice'));
    expect(profileAvatarColor('Alice')).not.toBe(profileAvatarColor('Bob'));
  });
});
