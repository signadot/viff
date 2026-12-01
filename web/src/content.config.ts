import { defineCollection } from 'astro:content';
import { glob } from 'astro/loaders';

// The docs live in ../docs and stay there — single source, no copy. The exclude
// list mirrors mkdocs' exclude_docs: pages that are repository-only, not published.
const docs = defineCollection({
  loader: glob({
    base: '../docs',
    pattern: [
      '**/*.md',
      '!articles/**', '!design/**', '!platform/**', '!overrides/**',
      '!reference/examples/**',
      '!platform.md', '!repository.md', '!seams.md', '!io.md', '!runners.md',
      '!task-control.md', '!attached-resolvers.md', '!change-events.md',
      '!cycle-throttle.md', '!external-tasks.md', '!deployment-and-steering.md',
      '!reference/up.md', '!reference/runners.md', '!reference/resolvers.md',
      '!reference/io.md', '!reference/iod.md', '!reference/runnerd.md', '!reference/store.md',
    ],
  }),
});

export const collections = { docs };
