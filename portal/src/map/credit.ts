const OSM = /openstreetmap/i;
const OVERTURE = /overture/i;

/**
 * The credits that stay visible on the map. OpenStreetMap's and Overture's are named explicitly
 * whenever any stocked map credits them; other lines are kept as they are.
 */
export function mapCredits(lines: string[]): string[] {
  const credits: string[] = [];
  if (lines.some((line) => OSM.test(line))) credits.push('© OpenStreetMap contributors');
  if (lines.some((line) => OVERTURE.test(line))) credits.push('© Overture Maps Foundation');
  for (const line of lines) {
    if (!OSM.test(line) && !OVERTURE.test(line) && !credits.includes(line)) credits.push(line);
  }
  return credits;
}
