export function profileAvatarColor(hue: number): string {
  // oxlint-disable-next-line elitea/no-raw-color -- on the list of legal exceptions
  return `hsl(${hue}, 50%, 40%)`;
}
