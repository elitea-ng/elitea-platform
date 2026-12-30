/**
 * Opens the copy that a fork made. The copy lives in another project, and the
 * project segment of the link selects it, so this is a full navigation. It is a
 * function of its own so that a test can see the link without leaving the page.
 */
export function navigateToCopy(link: string): void {
  window.location.assign(link);
}
