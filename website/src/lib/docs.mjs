import { spawnSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { dirname, posix } from 'node:path';
import { root } from 'astro:config/server';
import { createSatteriMarkdownProcessor } from '@astrojs/markdown-satteri';
import { renderMermaidSVG } from 'beautiful-mermaid';
import { docURL as url, readDocs } from './doc-tree.mjs';

const repository = 'https://github.com/tfukaza/zenloop';
const repositoryRoot = new URL('../', root);
const modulePath = 'github.com/tfukaza/zenloop/';
const sources = import.meta.glob('./**/*.md', {
  base: '../../../docs/public',
  eager: true, import: 'default', query: '?raw',
});
const { navigation, pages } = readDocs(sources);
export { navigation };
const pageByFile = new Map(pages.map(page => [page.file, page]));

const fence = (language, content) => `\`\`\`\`${language}\n${content.trimEnd()}\n\`\`\`\``;

function go(...args) {
  const result = spawnSync('go', args, { cwd: repositoryRoot, encoding: 'utf8' });
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error(`go ${args.join(' ')} failed: ${result.stderr}`);
  return result;
}

function packagePages() {
  const { stdout: packages } = go('list', '-f', '{{if ne .Name "main"}}{{.ImportPath}}{{end}}', './sdk/...', './code/...');
  return packages.split('\n')
    .filter(pkg => pkg.startsWith(modulePath) && !/(^|\/)(internal|examples|experiments)(\/|$)/.test(pkg))
    .map(pkg => {
      const name = pkg.slice(modulePath.length);
      return {
        pkg,
        name,
        slug: `reference/${name}`,
        title: `${name} API`,
        section: name.split('/')[0] === 'sdk' ? 'adk' : 'code',
      };
    });
}

export function docPaths() {
  const packages = packagePages();
  const authored = pages.flatMap(page => [page.slug, ...(page.aliases ?? [])].map(slug => ({
    params: { slug },
    props: { page, packages: page.packageIndex ? packages.filter(pkg => pkg.section === page.section) : [] },
  })));
  const references = packages.map(page => ({ params: { slug: page.slug }, props: { page } }));
  return [...authored, ...references];
}

function rewriteLink(node, context) {
  const file = context.data.astro.frontmatter.file;
  if (!file || /^(?:[a-z][a-z\d+.-]*:|[\/#?])/i.test(node.url)) return;
  const [, pathname, suffix] = node.url.match(/^([^?#]*)(.*)$/);
  const target = posix.join(dirname(file), pathname);
  const page = pageByFile.get(target);
  if (!page && !existsSync(new URL(target, repositoryRoot))) {
    throw new Error(`Missing repository link target in ${file}: ${node.url}`);
  }
  const destination = page?.href ?? `${repository}/blob/main/${target}`;
  context.setProperty(node, 'url', destination + suffix);
}

function renderDiagram(node, context) {
  if (node.lang !== 'mermaid') return;
  const description = node.value.match(/^[ \t]*accDescr:[ \t]*(\S.*)$/m);
  if (!description) {
    throw new Error(`Add an accDescr to the Mermaid diagram in ${context.data.astro.frontmatter.file}`);
  }

  const svg = renderMermaidSVG(node.value.replace(description[0], ''), {
    bg: '#fafbf8', fg: '#333c32', accent: '#596b4c',
    font: 'Arial', transparent: true, padding: 10, nodeSpacing: 16, layerSpacing: 28,
  }).replace(/^\s*@import[^\n]*\n/m, '');
  const src = `data:image/svg+xml;base64,${Buffer.from(svg).toString('base64')}`;
  const alt = description[1].trim().replaceAll('&', '&amp;').replaceAll('"', '&quot;').replaceAll('<', '&lt;');
  context.replaceNode(node, {
    type: 'html',
    value: `<figure class="doc-diagram"><img src="${src}" alt="${alt}"></figure>`,
  });
}

const renderer = createSatteriMarkdownProcessor({
  shikiConfig: { theme: 'github-light' },
  mdastPlugins: [
    { name: 'repository-links', link: rewriteLink, definition: rewriteLink },
    { name: 'mermaid-diagrams', code: renderDiagram },
  ],
});

function renderExample(page) {
  const { body } = page;
  const marker = body.match(/^<!-- go:(example|source) -->$/m);
  if (!marker) return body;
  const preceding = body.slice(0, marker.index).trimEnd();
  const lastLine = preceding.slice(preceding.lastIndexOf('\n') + 1);
  const link = lastLine.match(/^\[[^\]]+\]\(([^\s)]+)\)\.?$/);
  if (!link) {
    throw new Error(`Place a link to the Go example immediately above ${marker[0]} in ${page.file}`);
  }
  const file = posix.join(dirname(page.file), link[1]);
  if (!/^(sdk|docs)\/examples\/.+\/main\.go$/.test(file)) throw new Error(`Invalid Go example path: ${file}`);
  const source = readFileSync(new URL(file, repositoryRoot), 'utf8');
  if (marker[1] === 'source') return body.replace(marker[0], fence('go', source));
  const command = `go run ./${dirname(file)}`;
  const program = [
    '<details>',
    '<summary>Complete runnable program</summary>',
    '',
    'Run from the repository root with `OPENAI_API_KEY` set. The program sends a real provider request.',
    '',
    fence('sh', command),
    '',
    fence('go', source),
    '',
    '</details>',
  ].join('\n');

  const run = source.match(/^func run\([^\n]*\n[\s\S]*?^\}/m);
  const excerpt = run ? `${fence('go', run[0])}\n\n` : '';
  return body.replace(marker[0], `## Example\n\n${excerpt}${program}`);
}

function authoredBody(page, packages) {
  const parts = [renderExample(page)];
  if (page.api) {
    parts.push(`## API reference\n\n[Exported types, fields, functions, and methods](${url(`reference/${page.api}`)}).`);
  }

  if (packages.length) {
    parts.push([
      '## Go package reference',
      '',
      '| Package | Import path |',
      '| --- | --- |',
      ...packages.map(pkg => `| [\`${pkg.name}\`](${url(pkg.slug)}) | \`${pkg.pkg}\` |`),
    ].join('\n'));
  }
  return parts.join('\n\n');
}

export async function renderDoc(page, packages) {
  const body = page.pkg
    ? `Import \`${page.pkg}\`.\n\n[Source](${repository}/tree/main/${page.name})\n\n${fence('go', go('doc', '-all', page.pkg).stdout)}`
    : authoredBody(page, packages);
  const { code, metadata } = await (await renderer).render(`# ${page.title}\n\n${body}\n`, {
    frontmatter: { file: page.file },
  });
  return { html: code, headings: metadata.headings, navigation };
}
