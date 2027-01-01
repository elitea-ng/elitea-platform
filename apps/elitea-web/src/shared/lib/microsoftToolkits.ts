/**
 * The toolkit types whose person signs in with the Microsoft sign-in of the saved credential
 * (`features/microsoft-login`), not with the generic OAuth dialog. The client secret of these
 * credentials stays in Main, and only Main's own callback address is registered with Microsoft.
 * SharePoint keeps its own flow.
 */
const MICROSOFT_LOGIN_TOOLKITS: ReadonlySet<string> = new Set([
  'onedrive',
  'outlook',
  'outlook_calendar',
  'teams',
]);

export function usesMicrosoftLogin(toolkitType: string | undefined): boolean {
  return toolkitType !== undefined && MICROSOFT_LOGIN_TOOLKITS.has(toolkitType);
}
