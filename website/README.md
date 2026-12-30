# ZenLoop website

Run `npm ci`, then `npm run dev`. `npm run build` builds the static site, and `npm run preview` serves the result.

## Documentation maintenance

Edit the Markdown in [`docs/public`](../docs/public/). The sidebar follows the numbered folders and files under `adk` and `code`. For example, the ADK Quickstart lives in [`adk/01-quickstart.md`](../docs/public/adk/01-quickstart.md). The [documentation index](../docs/README.md) lists where to put plans, examples, benchmarks, and other engineering records.

Prefix each folder and file with its position among siblings, such as `01-` or `02-`. The page’s YAML frontmatter supplies its public `slug`, so reordering a file preserves its site URL. The first heading supplies the page title, and an optional `label` overrides the sidebar text. Mark one page per product with `start: true`. Update Markdown links that point to any renamed file.

Both products start with a standalone Quickstart, followed by Architecture, Reference, and Guides. Order Architecture from individual components through session behavior to deployment boundaries. Keep Architecture code-free. Use Mermaid diagrams to show relationships or flows, with a one-line `accDescr:` after the diagram declaration.

Open Reference topics with the core behavior, then add a compact table of the relevant APIs, commands, or configuration before the example. Use Guides for workflows with multiple steps or components. Use second-level headings for the page outline. When combining pages, put retired slugs in the destination's `aliases` and check links to moved sections. `/docs/` opens the ADK Quickstart.

To embed a runnable example, put `<!-- go:example -->` below a standalone relative link to its `main.go`. Use `<!-- go:source -->` to show the complete program inline. The site reads the program from that link and builds package reference pages using `go doc`. The website build requires Node and the Go toolchain declared in `go.work`. Run `npm run check:links` after building to check site links, heading anchors, and the absence of code blocks in Architecture.

`npm test` checks documentation ordering and sand simulation. `npm run assets` regenerates Three.js files in `public/`. The website runs from the repository workspace and has its own Node dependencies.

Typography uses locally hosted Geist Serif, Geist Mono, and Geist Sans from vercel/geist-font (Mono source commit `2e554ff2ea3979b63afe770af6424eb8b9490a74`). The SIL Open Font License is retained in `public/assets/Geist-LICENSE.txt`. Shared colors and fonts live in `public/theme.css`.

## Homepage and deployment

Edit `src/pages/index.astro` for the homepage. The memory charts in `src/components/Benchmarks.astro` each read the completed [October 30 comparison](../experiments/bench/reports/2026-10-30-zenloop-comparison-summary.json) at build time. When switching reports, verify that all eight harnesses completed both workloads, then update the date, methodology and summary alongside the import.

Build from the full checkout with `npm run build` in `website/`, then run `npm run check:links`. Only the generated `website/dist/` directory needs to be uploaded to a static host.
