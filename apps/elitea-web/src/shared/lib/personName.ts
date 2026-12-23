/** What to call a person: the name of the account, or its e-mail address when it has none (issue 4456). */
export function personName(person: Readonly<Record<string, unknown>>): string | undefined {
  return [person['name'], person['email']].find((value): value is string => typeof value === 'string' && value.trim() !== '');
}
