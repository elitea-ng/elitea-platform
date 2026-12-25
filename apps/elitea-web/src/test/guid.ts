/** The GUID a test or a story uses for its n-th object: `guid(7)` is `00000007-0000-4000-8001-000000000000`. */
export function guid(n: number): string {
  return `${String(n).padStart(8, '0')}-0000-4000-8001-000000000000`;
}
