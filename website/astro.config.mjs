import { defineConfig } from 'astro/config';
import navigation from '../docs/navigation.json' with { type: 'json' };

export default defineConfig({
  redirects: {
    '/docs': `/docs/${navigation.sections.adk.start}/`,
  },
  markdown: {
    shikiConfig: {
      theme: 'github-light',
    },
  },
});
