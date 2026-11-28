# Zenloop website

Run `npm ci`, then `npm run dev`. `npm run build` builds the static site, and `npm run preview` serves the result.

## Documentation maintenance

Edit the Markdown in [`../docs/`](../docs/README.md). Astro imports those files directly, and the dev server picks up edits without a generation step. [`../docs/navigation.json`](../docs/navigation.json) defines each section’s starting guide and sidebar tree. A folder has a `label` and `children`. A page has a `slug` for its public route and a Markdown `file`. The first heading supplies the page title. Set a page’s `label` for a shorter sidebar link. Use relative Markdown links so the same files work on GitHub and on the website.

Both product sections have Architecture, Guides, and Reference folders. Order Architecture from individual components through session behavior to deployment boundaries. Use prose or tables for Architecture. Place code samples, runnable examples, commands, and configuration in Guides or Reference. `/docs/` opens the ADK getting-started guide.

To embed a runnable example, put `<!-- go:example -->` below a standalone relative link to its `main.go`. The site reads the program from that link and builds package reference pages using `go doc`. The website build requires Node and the Go toolchain declared in `go.work`. Run `npm run check:links` after building to check site links, heading anchors, and the absence of code blocks in Architecture.

`npm test` runs deterministic sand and letter checks. `npm run assets` regenerates browser dependencies and font geometry. The website runs from the repository workspace and has its own Node dependencies.

Typography uses locally hosted Geist Serif, Geist Mono, and Geist Sans from vercel/geist-font (Mono source commit `2e554ff2ea3979b63afe770af6424eb8b9490a74`). The SIL Open Font License is retained in `assets/Geist-LICENSE.txt`. Shared colors and fonts live in `public/theme.css`.
