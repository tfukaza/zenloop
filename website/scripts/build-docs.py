"""Publish the catalog and repository contracts without maintaining copied guides."""
import json, re, subprocess
from pathlib import Path
ROOT=Path(__file__).resolve().parents[2]
SITE=ROOT/'website'
OUT=SITE/'src/pages/docs'
CAT=json.loads((SITE/'scripts/docs-catalog.json').read_text())
EXAMPLES=json.loads((SITE/'scripts/docs-examples.json').read_text())

def run(args,cwd=ROOT):
 return subprocess.check_output(args,cwd=cwd,text=True,stderr=subprocess.STDOUT).strip()
def api_excerpt(source):
 # Show the API-bearing body; keep process setup and bounded teardown in the full program.
 start=source.index('\tclient, err := openai.NewClient')
 end=source.index('\nfunc main()')
 body=source[start:end].rstrip()
 cleanup=re.compile(r'\tdefer func\(\) \{\n\t\tcleanup, done := context.WithTimeout.*?\n\t\}\(\)\n',re.S)
 body=cleanup.sub('',body)
 # Explicit lifecycle calls remain visible without repeating the process-level cleanup machinery.
 session_check='if err != nil {\n\t\treturn err\n\t}\n'
 pos=body.find('session, err := sdk.NewSession')
 if pos>=0:
  after=body.index(session_check,pos)+len(session_check)
  body=body[:after]+'\tdefer session.Close(context.Background())\n'+body[after:]
 pos=body.find('broker, err := remote.New')
 if pos>=0:
  after=body.index(session_check,pos)+len(session_check)
  body=body[:after]+'\tdefer broker.Close(context.Background())\n'+body[after:]
 return 'func example(ctx context.Context) error {\n'+body+(('\n'+source[source.index('const (\n\tToFahrenheitName'):]) if 'const (\n\tToFahrenheitName' in source else '')

def example_section(slug):
 name=EXAMPLES.get(slug)
 if not name:return ''
 path='examples/docs/'+name+'/main.go'
 note={
  'progress':'Registers one optional OnEvent callback for model, tool, turn, and task progress. The root remains idle after its answer, and Session.WaitClosed observes shutdown after Ctrl-C. Set DeleteOnTaskEnd to true before constructing the session for a disposable root.',
  'first-agent':'Creates a real provider model, starts a task, and prints the answer.',
  'tools':'Lets the model invoke a typed temperature-conversion tool and use its result.',
  'team':'Starts one lead task. The lead launches two specialist reviews asynchronously, waits for their results, and returns a consolidated recommendation.',
  'retained-team':'Prepare risk and validation reviewers without inference, start the root recursively, and print its consolidated recommendation.',
  'callbacks':'Observes model calls and task completion while a real model answers the prompt.',
  'history':'Runs two prompts on the same agent and prints the retained conversation.',
  'update':'Applies a system-prompt update and waits for it before starting a task.',
  'structured':'Requests schema-validated completion and prints TaskResult.Output as JSON.',
  'skills':'Registers a real SKILL.md and asks the model to load and apply it.',
  'files':'Gives a provider-backed agent the read tool to summarize the repository README.',
  'background':'Starts a host-requested read operation, joins its result, then runs a model task.',
  'harness':'Binds typed harness configuration to a real model and constructs an SDK session.',
  'garden':'Connects a real-model session to an existing Garden broker, publishes a review instruction to its inbox, then asks the model to use that message. The service must use namespace demo.'
 }[name]
 setup=''
 if name=='garden':setup+='export GARDEN_SOCKET="/absolute/path/to/garden.sock"\n'
 source=(ROOT/path).read_text()
 return '\n## Example\n\n'+note+' The function below accepts the caller’s context. Provider effort is configured beside the model ID, and the root definition is passed separately from session-wide configuration. Credentials default to `OPENAI_API_KEY`, read for each request. Set it before running; no keychain fallback is used.\n\n```go\n'+api_excerpt(source)+'\n```\n\n<details>\n<summary>Complete runnable program and setup</summary>\n\nRun from the repository root. These examples use `gpt-6.1-sol` and make real provider requests; model output can vary. The complete program adds imports, Ctrl-C handling, bounded cleanup, and command-line error reporting.\n\n```sh\n'+setup+'go run ./examples/docs/'+name+'\n```\n\n[Example source](https://github.com/tfukaza/zenloop/blob/main/'+path+')\n\n```go\n'+source+'\n```\n\n</details>\n'

def page(slug,title,text):
 p=OUT/(slug+'.md');p.parent.mkdir(parents=True,exist_ok=True)
 depth=len(p.relative_to(SITE/'src/pages').parts)-1
 text=example_section(slug)+'\n'+text
 p.write_text('---\nlayout: '+ '../'*(depth+1)+'layouts/Docs.astro\ntitle: '+json.dumps(title)+'\n---\n\n# '+title+'\n\n'+text+'\n')
def contract(path):
 source=ROOT/path
 s=source.read_text()
 def link(m):
  dest=m[2]
  if '://' in dest or dest.startswith('#') or dest.startswith('mailto:'): return m[0]
  target,sep,frag=dest.partition('#')
  resolved=(source.parent/target).resolve()
  if resolved.suffix=='.md':
   candidates=[row[0] for row in CAT if row[4] and (ROOT/row[4]).resolve()==resolved]
   if candidates:return '['+m[1]+'](/docs/'+candidates[0]+'/'+('#'+frag if sep else '')+')'
  try: dest='https://github.com/tfukaza/zenloop/blob/main/'+str(resolved.relative_to(ROOT))+('#'+frag if sep else '')
  except ValueError:pass
  return '['+m[1]+']('+dest+')'
 s=re.sub(r'\[([^\]]+)\]\(([^)]+)\)',link,s)
 s=re.sub(r'^# (.+)$',r'## \1',s,flags=re.M)
 return s
packages=run(['go','list','./sdk/...','./code/...']).splitlines()
packages=[p for p in packages if '/internal' not in p and not p.endswith('/cli')]+['github.com/tfukaza/zenloop/garden']
index=[]
for pkg in packages:
 short=pkg.removeprefix('github.com/tfukaza/zenloop/')
 slug='reference/'+short
 docs=run(['go','doc','-all','.'] if short=='garden' else ['go','doc','-all',pkg], ROOT/'garden' if short=='garden' else ROOT)
 page(slug,short+' API',f'Import `{pkg}`. This reference includes all exported declarations and their source comments.\n\n[Source](https://github.com/tfukaza/zenloop/tree/main/{short})\n\n```go\n'+docs+'\n```')
 index.append((short,slug))
for row in CAT:
 slug,title,group,intro,source,pkg,*example=row
 body=intro+'\n\n'
 extra=SITE/'content'/(slug+'.md')
 if extra.exists():body+=extra.read_text()+'\n\n'
 if slug=='sdk/tool-assistant':
  tool_source=(ROOT/'examples/docs/tools/main.go').read_text()
  declaration=tool_source.index('const (\n\tToFahrenheitName')
  callback=tool_source.index('func (t ToFahrenheit) Describe')
  body=body.replace('{{TOOL_DEFINITION}}','```go\n'+tool_source[declaration:callback].strip()+'\n```')
  body=body.replace('{{TOOL_DESCRIPTION}}','```go\n'+tool_source[callback:].strip()+'\n```')
  complete=example_section('sdk/tools')
  body=body.replace('{{TOOL_PROGRAM}}',complete[complete.index('<details>'):])

 if example:
  path=example[0]
  body+='## Complete example\n\nRun `go run ./'+str(Path(path).parent)+'` from the repository root.\n\n```go\n'+(ROOT/path).read_text()+'\n```\n\n'
 if source:body+='## Detailed contract and examples\n\n'+contract(source)+'\n\n'
 if pkg:body+='## API reference\n\n[Exported types, fields, functions, and methods](/docs/reference/'+pkg+'/).\n\n'
 if slug in ['sdk/api','harness/api','garden/api']:
  for name,url in index:
   if (slug=='sdk/api' and name.startswith('sdk')) or (slug=='harness/api' and name.startswith('code')) or (slug=='garden/api' and (name=='garden' or name.startswith('sdk/messaging'))):body+='- [`'+name+'`](/docs/'+url+'/)\n'
 if slug=='index':
  for section in ['Start here','Core SDK','Advanced','Coding harness','Garden']:
   body+='\n## '+section+'\n\n'+''.join('- ['+r[1]+'](/docs/'+r[0]+'/)\n' for r in CAT if r[2]==section and r[0]!='index')
 if slug in ['harness/cli','garden/api']:
  helptext=run(['go','run','./cli','-h'],ROOT/'garden') if slug=='garden/api' else ''
  if helptext:body+='\n## Executable flags\n\n```text\n'+helptext+'\n```\n'
 body+='\n## Continue reading\n\n'+''.join('- ['+r[1]+'](/docs/'+r[0]+'/)\n' for r in CAT if (r[0] in ['sdk/tool-generation','sdk/tools','sdk/first-agent'] if slug=='sdk/tool-assistant' else r[2]==group and r[0]!=slug))
 page(slug,title,body.replace('/docs/index/', '/docs/'))
# Preserve existing public URLs using the source contracts, not copies maintained by hand.
for p in sorted((ROOT/'docs').glob('*.md')):
 old=OUT/(p.stem+'.md')
 if old.exists() and p.stem!='index':page(p.stem,p.stem.replace('-',' ').capitalize(),contract(str(p.relative_to(ROOT))))
page('tutorial','Build an agent','Begin with [your first SDK agent](/docs/sdk/first-agent/), then add [tools](/docs/sdk/tool-assistant/) and [subagents](/docs/sdk/agent-team/).')
page('garden','Garden',contract('garden/README.md'))
page('api','API reference','See the [SDK index](/docs/sdk/api/), [harness index](/docs/harness/api/), and [Garden reference](/docs/garden/api/).')
(SITE/'src/docs-navigation.json').write_text(json.dumps([{'slug':r[0],'title':r[1],'group':r[2]} for r in CAT],indent=2)+'\n')
print(f'Published {len(CAT)} planned pages and {len(index)} package references.')
