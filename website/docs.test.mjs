import assert from 'node:assert/strict';
import { globSync, readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { readDocs } from './src/lib/doc-tree.mjs';

const sources = {
  './code/2-architecture/1-agents.md': '---\nslug: harness/architecture/agents\n---\n# Project agents\n',
  './adk/2-architecture/1-agents.md': '---\nslug: sdk/architecture/agents\n---\n# Agents\n',
  './adk/10-reference/1-models/2-model-selection.md': `---
slug: sdk/models
aliases: [reasoning-providers]
api: sdk/model
---

# Model selection

Choose a model.
`,
  './adk/10-reference/2-api-reference.md': '---\nslug: sdk/api\npackageIndex: true\n---\n# ADK Reference\n',
  './adk/11-guides/10-tool-workers.md': '---\nslug: sdk/worker-deployment\n---\n# Deploy a tool worker\n',
  './code/1-quickstart.md': '---\nslug: harness/first-task\nstart: true\n---\n# Quickstart\n',
  './adk/1-quickstart.md': '---\nslug: sdk/first-agent\nstart: true\n---\n# Quickstart\n',
};

test('numbered paths set sidebar order independently of public routes', () => {
  const { navigation } = readDocs(sources);
  const [adk, code] = navigation;
  const [quickstart, , reference, guides] = adk.items;

  assert.equal(adk.href, '/docs/sdk/first-agent/');
  assert.equal(code.href, '/docs/harness/first-task/');
  assert.deepEqual(adk.items.map(item => item.label ?? item.title), ['Quickstart', 'Architecture', 'Reference', 'Guides']);
  assert.equal(quickstart.href, adk.href);
  assert.equal(quickstart.group, undefined);
  assert.deepEqual(guides.children.map(page => page.title), ['Deploy a tool worker']);
  assert.deepEqual(reference.children.map(item => item.label ?? item.title), ['Models', 'ADK Reference']);
  const [models, api] = reference.children;
  const [model] = models.children;
  assert.equal(model.href, '/docs/sdk/models/');
  assert.deepEqual(model.aliases, ['reasoning-providers']);
  assert.equal(model.api, 'sdk/model');
  assert.equal(model.body, 'Choose a model.');
  assert.equal(api.packageIndex, true);
});

test('architecture groups follow the public docs tree', () => {
  const docs = new URL('../docs/public/', import.meta.url);
  const files = globSync('**/*.md', { cwd: fileURLToPath(docs) });
  const publicSources = Object.fromEntries(files.map(file => [
    `./${file}`, readFileSync(new URL(file, docs), 'utf8'),
  ]));
  const { navigation } = readDocs(publicSources);
  const [adk, code] = navigation.map(section => section.items.find(item => item.label === 'Architecture').children);
  const [overview, tools, runtime, isolation] = adk;
  const titles = group => group.children.map(page => page.title);

  assert.deepEqual(adk.map(group => group.label), ['Overview', 'Tools', 'Runtime', 'Containerization']);
  assert.deepEqual(titles(overview), ['Agents', 'Sessions', 'Agent teams']);
  assert.deepEqual(titles(tools), ['Tool discovery', 'MCP tools', 'Tool execution']);
  assert.equal(tools.children[1].href, '/docs/sdk/architecture/mcp-tools/');
  assert.equal(tools.children[2].href, '/docs/sdk/architecture/tool-execution/');
  assert.deepEqual(titles(runtime), ['Session context', 'Subagent lifecycle', 'Agent messaging']);
  assert.deepEqual(titles(isolation), ['Tool workers', 'Provider credentials']);
  assert.deepEqual(code.map(item => item.title ?? item.label), [
    'Project agents', 'Code sessions', 'Message broker', 'Containerization',
  ]);
  assert.deepEqual(titles(code[3]), ['Isolation options', 'Command sandboxes', 'Managed tool containers', 'MCP connectors']);
});

test('a new file cannot reuse an existing public route or alias', () => {
  const duplicate = { ...sources, './adk/11-guides/3-example.md': '---\nslug: reasoning-providers\n---\n# Example\n' };
  assert.throws(() => readDocs(duplicate), /Duplicate docs route \/docs\/reasoning-providers\//);
});

test('the Quickstart is the standalone start page', () => {
  const { './adk/1-quickstart.md': quickstart, ...otherPages } = sources;
  const nested = { ...otherPages, './adk/11-guides/1-quickstart.md': quickstart };
  assert.throws(() => readDocs(nested), /Only the standalone Quickstart/);
});
