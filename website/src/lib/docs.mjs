import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { dirname, posix } from 'node:path';
import { root } from 'astro:config/server';
import { createSatteriMarkdownProcessor } from '@astrojs/markdown-satteri';
import catalog from '../../../docs/navigation.json';

const repository = 'https://github.com/tfukaza/zenloop';
const repositoryRoot = new URL('../', root);
const modulePath = 'github.com/tfukaza/zenloop/';
const sources = import.meta.glob('../../../docs/**/*.md', {
  eager: true, import: 'default', query: '?raw',
});
const url = slug => `/docs/${slug}/`;

function readItems(entries, section) {
  return entries.map(({ children, ...entry }) => {
    if (children) return { label: entry.label, children: readItems(children, section) };
    const file = `docs/${entry.file}`;
    const source = sources[`../../../${file}`];
    const [, title, body] = source?.match(/^# (.+)\r?\n([\s\S]*)$/) ?? [];
    if (!title) throw new Error(`Missing document or top-level heading: ${file}`);
    return { ...entry, section, file, title, href: url(entry.slug), body: body.trim() };
  });
}

function collectPages(items) {
  return items.flatMap(item => item.children ? collectPages(item.children) : [item]);
}

const navigation = Object.entries(catalog.sections).map(([id, { title, start, items }]) => ({
  id,
  title,
  href: url(start),
  items: readItems(items, id),
}));
const pages = navigation.flatMap(section => collectPages(section.items));
const pageByFile = new Map(pages.map(page => [page.file, page]));

const list = items => items.map(({ title, slug }) => `- [${title}](${url(slug)})`).join('\n');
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
  const destination = page?.href ?? `${repository}/blob/main/${target}`;
  context.setProperty(node, 'url', destination + suffix);
}

const renderer = createSatteriMarkdownProcessor({
  shikiConfig: { theme: 'github-light' },
  mdastPlugins: [{
    name: 'repository-links',
    link: rewriteLink,
    definition: rewriteLink,
  }],
});

function renderExample(page) {
  const { body } = page;
  const marker = body.match(/^<!-- go:(example|program) -->$/m);
  if (!marker) return body;
  const preceding = body.slice(0, marker.index).trimEnd();
  const lastLine = preceding.slice(preceding.lastIndexOf('\n') + 1);
  const link = lastLine.match(/^\[[^\]]+\]\(([^\s)]+)\)\.?$/);
  if (!link) {
    throw new Error(`Place a link to the Go example immediately above ${marker[0]} in ${page.file}`);
  }
  const file = posix.join(dirname(page.file), link[1]);
  if (!/^(sdk|code)\/examples\/.+\/main\.go$/.test(file)) throw new Error(`Invalid Go example path: ${file}`);
  const source = readFileSync(new URL(file, repositoryRoot), 'utf8');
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

  if (marker[1] === 'program') {
    const declaration = source.indexOf('const (\n\tToFahrenheitName');
    const callback = source.indexOf('func (t ToFahrenheit) Describe');
    if (declaration === -1 || callback <= declaration) throw new Error(`Missing tool snippets in ${file}`);
    return body
      .replace('<!-- go:tool-definition -->', fence('go', source.slice(declaration, callback)))
      .replace('<!-- go:tool-description -->', fence('go', source.slice(callback)))
      .replace(marker[0], program);
  }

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
    parts.push(`## Go package reference\n\n${list(packages.map(pkg => ({ ...pkg, title: `\`${pkg.name}\`` })))}`);
  }

  if (page.slug === 'broker/api') {
    const packages = ['code/broker', 'code/brokerclient', 'sdk/messaging'];
    parts.push(`## Go packages\n\n${list(packages.map(name => ({ slug: `reference/${name}`, title: `\`${name}\`` })))}`);
    const { stderr: flags } = go('run', './code/broker/cli', '-h');
    parts.push(`## Executable flags\n\n${fence('text', flags.replace(/^Usage of .+:/, 'Usage of zlc-broker:').replaceAll('\t', '    '))}`);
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
