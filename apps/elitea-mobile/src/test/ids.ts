/**
 * GUIDs for the tests, taken from the examples of the contract (`services/elitea-main/api/openapi/v2.yaml`).
 * A test that needs two objects of one kind uses the OTHER_ constant.
 */
export const PROJECT = '254d24d7-d582-43db-8eba-218657890e39';
export const OTHER_PROJECT = '850fe5f8-922f-41ae-9a89-10ad6999b6ab';
export const THIRD_PROJECT = '7b42fb5f-21da-4234-bd3d-504e69f663da';
export const CHAT = '0192f5e2-7c3a-7b1e-8a9d-2b4c6d8e1b04';
export const OTHER_CHAT = '0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a';
export const THIRD_CHAT = '0193a1c4-9b2e-7d01-8c11-4a5e6f7a8b9c';
export const AGENT = '66c32f2a-cf41-4b52-9e60-419965a1015e';
export const OTHER_AGENT = 'd4844a73-faa1-4b73-8e7b-992ddd1a3d55';
export const THIRD_AGENT = '8d138d61-8c56-40f4-8cb7-5b90455bd57b';
export const VERSION = '3dcfb7c9-4355-4923-882a-98f74d764040';
export const OTHER_VERSION = '25c8c0e2-1ed1-4d07-8ee6-0a0b503ce8c9';
export const TOOLKIT = 'f68a0eec-df38-4c0e-b654-a1063fdf815c';
export const SKILL = '0acf31b0-f480-4d3a-bf3e-0d86c54029af';

/** More GUIDs from the same examples, for a test that needs many distinct ids. */
const MORE: readonly string[] = [
  '6f1c2d3e-4a5b-4c6d-8e7f-901234567890',
  'a5d409dc-e3ff-4e37-a40d-b39455c0483f',
  '9d4c2b1a-8e7f-4d6c-b5a4-3c2d1e0f9a8b',
  '6f1c2a4e-8b3d-4e5f-9a7b-1c2d3e4f5a6b',
  '3f2b8c1e-5a7d-4e2f-9b1c-6d0e4a8f2c31',
  '0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c10',
  '7f0c3c9a-2d4e-4b8f-9a51-0d6c2f1e8b11',
  '79528926-bc15-4227-b024-5eefcadbb101',
  '3b9d2a40-7c55-4e1a-8f0b-6a2c9e4d1f20',
  '0192f5e2-7c3a-7b1e-8a9d-2b4c6d8e0f11',
  'cfa9e8af-dbf8-40f6-8337-c5c6a40c3994',
  '8078922a-60ef-4925-b5e8-0252076f043e',
  '6a1d2c3b-7e8f-4a5b-9c0d-1e2f3a4b5c6d',
  '5d6f0c1e-4c2a-4c1b-9a51-0c2d1d6b2a29',
  '0b9f3c52-4c1e-4f7a-9d55-2f1c8a6e7b10',
  '0b9c8d7e-6f5a-4b3c-8d2e-1f0a9b8c7d6e',
  '0192f5e2-7c3a-7b1e-8a9d-2b4c6d8e0f22',
  'd5397d9d-f2cd-4809-9f6a-aae5a39dfb61',
  '9f8e7d6c-5b4a-4392-8170-6f5e4d3c2b1a',
  '9b2f4a5e-3d7c-4c55-9f0e-6f2c8a1d4e71',
  '817a37ed-30b3-4e33-b9d2-2b5c41c1bb42',
  '7e8f9a0b-1c2d-4e3f-8a4b-5c6d7e8f9a0b',
  '7d1f6a52-0c55-4d5e-9a3e-6f0b1c2d3e4f',
  '7c1d2e3f-4a5b-4c6d-8e9f-0a1b2c3d4e5f',
  '7a6b5c4d-3e2f-4a1b-8c9d-0e1f2a3b4c5d',
  '72f988bf-86f1-41af-91ab-2d7cd011db47',
  '6f1e0a2b-3c4d-4e5f-8a9b-0c1d2e3f4a5b',
  '6f1c1d2e-7a1b-4c39-9d0e-2b6a5c4d3e21',
  '6c1f0a3e-2b7d-4e59-9a1c-0d8e7f6b5a41',
  '5f0c2a7e-2f7b-4a8e-9a1d-6d3e2b9c1f00',
  '5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47',
  '3f1c2a4e-8b7d-4c6a-9e1f-2d3b4a5c6e7f',
  '3b7c9e2a-1d4f-4a6b-8c0e-2f5a7d9b1c3e',
  '2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e',
  '13c75207-4615-45d2-a204-b4af94af8708',
  '10000000-0000-4000-8000-000000000031',
  '0b9e8d7c-6a5f-4e3d-8c2b-1a0f9e8d7c6b',
  '0b8f6c3e-5d1a-4c2b-9e7f-1a2b3c4d5e6f',
  '9e8d7c6b-5a4f-4e3d-8c2b-1a0f9e8d7c6b',
  '9a1e6b02-55c3-4d7e-b0f4-2e8c7d6a3b90',
  '8d2e4b71-0c9f-4a3e-b5d6-1f7a9c3e5b20',
  '8cd8d0b9-8950-48ca-9a54-518df80eef19',
  '80efd01d-0cf8-4615-ac6c-48a246c59c2a',
  '7d3f9a12-1b2c-4d5e-8f90-a1b2c3d4e5f6',
  '7a9c1e3f-5b7d-4f9a-9b1c-3d5e7f9a1b2c',
  '78a5fae4-9204-472a-a76e-7df241d0981a',
  '6f1d2c3b-4a5e-4f60-8a71-b2c3d4e5f607',
  '6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b',
  '6f1c2a3e-8b4d-4f5a-9c6b-7d8e9f0a1b2c',
  '6b1f3f0e-6a52-4d0b-9a55-7f3c2f2f7a10',
  '6b0f9e4c-2a1d-4c3b-9e8f-7a6b5c4d3e2f',
  '6765ee8d-bad0-4296-84f8-584c1807780c',
  '61dfdfaa-c526-47e1-a0a9-5f7cab7de1ca',
  '5c6d7e8f-9a0b-4c1d-8e2f-3a4b5c6d7e8f',
  '5c2e8f1a-3b7d-4e9c-a0f6-1d8b2c4e6a90',
  '4e5f6a7b-8c9d-4e0f-9a1b-2c3d4e5f6a7b',
  '3f2b8d4e-1a2c-4b5d-9e8f-7a6b5c4d3e2f',
  '3f2a9c1e-7b4d-4e8a-9c2f-1d6b5a4e3c21',
];
const handed = new Map<number, string>();

/**
 * A distinct GUID for the small number a test used before contract 2.0: the same number gives the
 * same GUID in one test file, and two numbers never share one. The first calls take the named ids
 * above, the rest the further examples, then made-up ones.
 */
export function gid(n: number): string {
  const known = handed.get(n);
  if (known !== undefined) return known;
  const pool = [PROJECT, OTHER_PROJECT, THIRD_PROJECT, CHAT, OTHER_CHAT, THIRD_CHAT, AGENT, OTHER_AGENT, THIRD_AGENT, VERSION, OTHER_VERSION, TOOLKIT, SKILL, ...MORE];
  // Past the examples: a made-up GUID that carries the number, so a test may use as many as it needs.
  const next = pool.find((candidate) => ![...handed.values()].includes(candidate)) ?? `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;
  handed.set(n, next);
  return next;
}
