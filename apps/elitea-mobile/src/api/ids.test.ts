import { isObjectId, objectIdSchema, parseObjectId, wireId } from '@/api/ids';

const GUID = '3f2b8c1e-5a47-4d6b-9e0f-1c2d3e4f5a6b';

describe('object ids', () => {
  it('accepts a positive whole number and a GUID, nothing else', () => {
    expect(isObjectId(7)).toBe(true);
    expect(isObjectId(GUID)).toBe(true);
    for (const bad of [0, -1, 1.5, Number.NaN, '', '7', 'abc', null, undefined, {}]) expect(isObjectId(bad)).toBe(false);
  });

  it('reads a number, its text and a GUID into one form each', () => {
    expect(parseObjectId(7)).toBe(7);
    expect(parseObjectId('7')).toBe(7);
    expect(parseObjectId(GUID.toUpperCase())).toBe(GUID);
    for (const bad of ['', '0', '07', '7x', 'not-an-id', null, undefined, 0]) expect(parseObjectId(bad)).toBeNull();
  });

  it('keeps a saved number and a GUID in stored state', () => {
    expect(objectIdSchema.safeParse(42).success).toBe(true);
    expect(objectIdSchema.safeParse(GUID).success).toBe(true);
    expect(objectIdSchema.safeParse('42').success).toBe(false);
    expect(objectIdSchema.safeParse(0).success).toBe(false);
    expect(objectIdSchema.parse(GUID.toUpperCase())).toBe(GUID);
  });

  it('passes an id to the generated client unchanged', () => {
    expect(wireId(GUID)).toBe(GUID);
    expect(wireId(5)).toBe(5);
  });
});
