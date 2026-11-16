# Zenloop website

Run `npm ci`, then `npm run dev`. `npm run build` refreshes documentation and builds the static site; `npm run preview` serves the result.

## Documentation maintenance

`scripts/docs-catalog.json` contains the 36-page outline and navigation. Additional authored material belongs in `content/` under the page slug. `scripts/build-docs.py` publishes the catalog, repository contracts, and full public API references into Astro pages. Edit contracts in the root `docs/` directory or Garden README; do not maintain a second copy in generated pages. Run `npm run docs` to refresh after source changes. Generation requires Python 3 and Go 1.26+ in addition to Node.

`npm test` runs deterministic sand and letter checks. `npm run assets` regenerates browser dependencies and font geometry. The nested Go module keeps website dependencies outside the SDK module.

Typography uses locally hosted Geist Serif, Geist Mono, and Geist Sans from vercel/geist-font (Mono source commit `2e554ff2ea3979b63afe770af6424eb8b9490a74`). The SIL Open Font License is retained in `assets/Geist-LICENSE.txt`. Shared colors and fonts live in `public/theme.css`.
