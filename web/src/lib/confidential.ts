/** What making a confidential issue public shows, to confirm it. */
export function publishing(comments: number): string {
  const said = comments === 0 ? "its description" : comments === 1 ? "its description, its comment" : `its description, all ${comments} comments`;
  return `Everyone who can read this repository will see ${said} and its history, earlier titles included. You can't take back what they read.`;
}
