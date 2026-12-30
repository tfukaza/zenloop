import { parse } from 'yaml';

const sections = new Map([
  ['adk', 'ZenLoop ADK'],
  ['code', 'ZenLoop Code'],
]);

export const docURL = slug => `/docs/${slug}/`;

function readPage(file, source, section, group) {
  const [, frontmatter, title, body] = source.match(
    /^---\r?\n([\s\S]*?)\r?\n---\r?\n\s*# (.+)\r?\n([\s\S]*)$/,
  ) ?? [];
  if (!title) throw new Error(`Expected YAML frontmatter and a top-level heading in ${file}`);

  const { slug, aliases = [], label, api, packageIndex, start } = parse(frontmatter) ?? {};
  if (typeof slug !== 'string' || !slug) throw new Error(`Missing slug in ${file}`);
  if (!Array.isArray(aliases) || aliases.some(alias => typeof alias !== 'string' || !alias)) {
    throw new Error(`Expected a list of aliases in ${file}`);
  }
  return { slug, aliases, label, api, packageIndex, start, section, group, file, title, href: docURL(slug), body: body.trim() };
}

function folderName(name) {
  return name.replace(/^\d+-/, '');
}

function buildItems(entries) {
  const folders = new Map();
  const items = [];
  for (const { path, page } of entries) {
    const [name, ...rest] = path;
    if (!rest.length) {
      items.push([name, page]);
      continue;
    }
    if (!folders.has(name)) folders.set(name, []);
    folders.get(name).push({ path: rest, page });
  }
  for (const [name, children] of folders) {
    const label = folderName(name).replaceAll('-', ' ');
    items.push([name, { label: label[0].toUpperCase() + label.slice(1), children: buildItems(children) }]);
  }
  return items
    .sort(([a], [b]) => Number.parseInt(a, 10) - Number.parseInt(b, 10) || a.localeCompare(b, 'en'))
    .map(([, item]) => item);
}

export function readDocs(sources) {
  const entries = Object.entries(sources).map(([relativePath, source]) => {
    const file = `docs/public/${relativePath.slice(2)}`;
    const [section, ...path] = relativePath.slice(2).split('/');
    if (!sections.has(section) || path.length === 0 || path.some(name => !/^\d+-.+/.test(name))) {
      throw new Error(`Expected a numbered Markdown file and numbered folders under adk or code: ${file}`);
    }
    const group = path.length > 1 ? folderName(path[0]) : undefined;
    const page = readPage(file, source, section, group);
    if (Boolean(page.start) !== (group === undefined)) {
      throw new Error(`Only the standalone Quickstart should have start: true: ${file}`);
    }
    return { path, page };
  });

  const pages = entries.map(({ page }) => page);
  const routes = new Set();
  for (const page of pages) {
    for (const route of [page.slug, ...page.aliases]) {
      if (routes.has(route)) throw new Error(`Duplicate docs route ${docURL(route)} in ${page.file}`);
      routes.add(route);
    }
  }

  const navigation = [...sections].map(([id, title]) => {
    const sectionEntries = entries.filter(({ page }) => page.section === id);
    if (!sectionEntries.some(({ page }) => page.group === 'architecture')) {
      throw new Error(`Missing Architecture folder for ${title}`);
    }
    const starts = sectionEntries.filter(({ page }) => page.start);
    if (starts.length !== 1) throw new Error(`Mark one ${title} page with start: true`);
    return { id, title, href: starts[0].page.href, items: buildItems(sectionEntries) };
  });

  return { navigation, pages };
}
