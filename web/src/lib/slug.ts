// Map a docs collection id to its route. A section's README becomes the bare
// section path (systems/README -> systems); the top-level README is the landing.
export function slugForId(id: string): string {
  return id.replace(/\/readme$/i, '') || id;
}

export function isLandingReadme(id: string): boolean {
  return id.toLowerCase() === 'readme';
}
