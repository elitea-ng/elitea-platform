import { isObjectId, objectIdSchema, parseObjectId, projectOrPlatformIdSchema, requireId } from '@/api/ids';

const GUID = '3f2b8c1e-5a47-4d6b-9e0f-1c2d3e4f5a6b';

describe('object ids', () => {
  it('accepts a GUID and nothing else: not a number, not number text', () => {
    expect(isObjectId(GUID)).toBe(true);
    expect(isObjectId(GUID.toUpperCase())).toBe(true);
    for (const bad of [7, 0, -1, 1.5, Number.NaN, '', '7', '07', 'abc', '3f2b8c1e-5a47-4d6b-9e0f', null, undefined, {}]) expect(isObjectId(bad)).toBe(false);
  });

  it('reads a GUID in lower case; an old number or its text reads as nothing', () => {
    expect(parseObjectId(GUID.toUpperCase())).toBe(GUID);
    for (const bad of [7, '7', '', '0', '07', '7x', 'not-an-id', null, undefined, 0]) expect(parseObjectId(bad)).toBeNull();
  });

  it('keeps a GUID in stored state and refuses a saved number', () => {
    expect(objectIdSchema.safeParse(GUID).success).toBe(true);
    expect(objectIdSchema.parse(GUID.toUpperCase())).toBe(GUID);
    for (const bad of [42, '42', 0, '']) expect(objectIdSchema.safeParse(bad).success).toBe(false);
  });

  it('reads a row of the platform as null and a project as its GUID, never as 0', () => {
    expect(projectOrPlatformIdSchema.parse(null)).toBeNull();
    expect(projectOrPlatformIdSchema.parse(GUID)).toBe(GUID);
    for (const bad of [0, 7, '7', '', undefined]) expect(projectOrPlatformIdSchema.safeParse(bad).success).toBe(false);
  });

  it('requires an id where a query needs one', () => {
    expect(requireId(GUID)).toBe(GUID);
    expect(() => requireId(null)).toThrow();
    expect(() => requireId(undefined)).toThrow();
  });
});
