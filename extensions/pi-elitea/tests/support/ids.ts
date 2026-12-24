/**
 * GUIDs for the tests, taken from the examples of the contract (`services/elitea-main/api/openapi/v2.yaml`).
 * Ids of users, messages and participants are numbers and stay literals.
 */
export const PROJECT = "254d24d7-d582-43db-8eba-218657890e39";
export const OTHER_PROJECT = "850fe5f8-922f-41ae-9a89-10ad6999b6ab";
export const THIRD_PROJECT = "7b42fb5f-21da-4234-bd3d-504e69f663da";
export const FOURTH_PROJECT = "5c2e8f1a-3b7d-4e9c-a0f6-1d8b2c4e6a90";
export const CHAT = "0192f5e2-7c3a-7b1e-8a9d-2b4c6d8e1b04";
export const AGENT = "66c32f2a-cf41-4b52-9e60-419965a1015e";
export const OTHER_AGENT = "d4844a73-faa1-4b73-8e7b-992ddd1a3d55";
export const THIRD_AGENT = "8d138d61-8c56-40f4-8cb7-5b90455bd57b";
export const VERSION = "3dcfb7c9-4355-4923-882a-98f74d764040";
export const OTHER_VERSION = "25c8c0e2-1ed1-4d07-8ee6-0a0b503ce8c9";
export const SKILL = "0acf31b0-f480-4d3a-bf3e-0d86c54029af";
export const TOOLKIT = "f68a0eec-df38-4c0e-b654-a1063fdf815c";
export const OTHER_SKILL = "6f1c2d3e-4a5b-4c6d-8e7f-901234567890";

/** A skill of a fake server: differ from the example of the contract in their last group. */
export const skillGuid = (n: number): string => `0acf31b0-f480-4d3a-bf3e-${String(n).padStart(12, "0")}`;
/** The base version of a skill, and the public copy of it, derived so that each skill has its own. */
export const baseVersionOf = (skill: string): string => skill.replace(/^[0-9a-f]{8}/, "3dcfb7c9");
export const publicSkillOf = (skill: string): string => skill.replace(/^[0-9a-f]{8}/, "8cd8d0b9");

/** The nil GUID, and the path of the project list (the segment names no project). */
export const NIL = "00000000-0000-0000-0000-000000000000";
export const PROJECT_LIST = `/projects/project/default/${NIL}`;
