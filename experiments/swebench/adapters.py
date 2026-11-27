"""Native coding CLI configuration and evidence for the SWE-bench pilot.

Commands read the exact task prompt from stdin. Settings contain references to an
injected environment credential, never its value. The caller owns Docker process
lifetimes and records raw stdout/stderr alongside the normalized metrics.
"""

import json
from pathlib import Path

MODEL = 'claude-sonnet-4-5-20250929'
HARNESSES = ('zenloop', 'pi', 'claude')
MAX_OUTPUT_TOKENS = 8192


def _check(harness):
    if harness not in HARNESSES:
        raise ValueError('unknown harness: ' + harness)


def _write(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2) + '\n', encoding='utf-8')


def configure(home, workspace, harness, endpoint=None):
    """Create private run settings before the untrusted solver starts."""
    _check(harness)
    home, workspace = Path(home), Path(workspace)
    home.mkdir(parents=True, exist_ok=True)
    if harness == 'zenloop':
        model = {'provider': 'anthropic', 'id': MODEL, 'max_output_tokens': MAX_OUTPUT_TOKENS}
        if endpoint:
            model['base_url'] = endpoint
        _write(workspace / '.zenloop/config.yaml', {
            'session': {'credentials': {'anthropic': {'source': 'env', 'variable': 'ANTHROPIC_API_KEY'}}},
            'defaults': {
                'model': model, 'tools': ['read', 'write', 'edit', 'bash', 'search', 'glob'],
                'skills': [], 'subagents': [],
                'execution': {'bash': {'mode': 'foreground-only'}},
                'compaction': {'enabled': False},
                'limits': {'max_model_calls': 10000, 'model_timeout': '120s', 'tool_timeout': '120s'},
            },
        })
    elif harness == 'pi':
        provider = {'modelOverrides': {MODEL: {'maxTokens': MAX_OUTPUT_TOKENS}}}
        if endpoint:
            provider['baseUrl'] = endpoint
        _write(home / 'pi/models.json', {'providers': {'anthropic': provider}})
        _write(home / 'pi/settings.json', {
            'defaultThinkingLevel': 'off', 'compaction': {'enabled': False},
            'retry': {'enabled': False}, 'cacheWarming': 'off',
        })
    else:
        _write(home / 'claude-settings.json', {
            'alwaysThinkingEnabled': False,
            'skipDangerousModePermissionPrompt': True,
        })


def command(harness, endpoint=None):
    """Return argv for the pinned native CLI, with /testbed as process cwd."""
    _check(harness)
    if harness == 'zenloop':
        result = ['/opt/pilot/bin/zlc', '--provider', 'anthropic', '--model', MODEL,
                  '--cwd', '/testbed', '--transcript-dir', '/artifacts/transcripts',
                  '--json', '--verbose', '--max-output-tokens', str(MAX_OUTPUT_TOKENS)]
        if endpoint:
            result += ['--base-url', endpoint]
        return result
    if harness == 'pi':
        return ['/opt/pilot/bin/pi', '--provider', 'anthropic', '--model', MODEL,
                '--thinking', 'off', '--print', '--mode', 'json', '--offline',
                '--no-extensions', '--no-mcp', '--no-skills', '--no-prompt-templates',
                '--no-context-files', '--no-themes', '--no-approve',
                '--session-dir', '/artifacts/sessions',
                '--tools', 'read,write,edit,bash,grep,find,ls']
    return ['/opt/pilot/bin/claude', '--bare', '--print', '--verbose',
            '--output-format', 'stream-json', '--model', MODEL,
            '--setting-sources', '', '--settings', '/home/pilot/claude-settings.json',
            '--dangerously-skip-permissions', '--tools', 'Read,Write,Edit,Bash,Glob,Grep']


def environment(harness, home='/home/pilot', endpoint=None):
    """Nonsecret additions to the caller's explicitly constructed environment."""
    _check(harness)
    common = {'HOME': home, 'TERM': 'dumb', 'NO_COLOR': '1',
              'LANG': 'C.UTF-8', 'LC_ALL': 'C.UTF-8', 'PYTHONIOENCODING': 'utf-8'}
    if harness == 'pi':
        common.update(PI_CODING_AGENT_DIR=home + '/pi', PI_OFFLINE='1',
                      PI_SKIP_VERSION_CHECK='1', PI_TELEMETRY='0')
    elif harness == 'claude':
        common.update(CLAUDE_CONFIG_DIR=home + '/claude',
                      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1',
                      CLAUDE_CODE_DISABLE_BACKGROUND_TASKS='1', DISABLE_AUTO_COMPACT='1',
                      CLAUDE_CODE_MAX_OUTPUT_TOKENS=str(MAX_OUTPUT_TOKENS),
                      MAX_THINKING_TOKENS='0', ANTHROPIC_SMALL_FAST_MODEL=MODEL,
                      ANTHROPIC_DEFAULT_HAIKU_MODEL=MODEL,
                      ANTHROPIC_DEFAULT_SONNET_MODEL=MODEL,
                      ANTHROPIC_DEFAULT_OPUS_MODEL=MODEL)
    if endpoint and harness == 'claude':
        common['ANTHROPIC_BASE_URL'] = endpoint
    return common


def _records(text):
    records = []
    for line in text.split('\n'):
        if line.strip():
            value = json.loads(line)
            if not isinstance(value, dict):
                raise ValueError('CLI record must be an object')
            records.append(value)
    return records


def extract(harness, stdout, transcriptdir=None):
    """Normalize public CLI events without inventing missing counters or identity.

    Zenloop's ordinary transcript excludes provider replay; its configured model
    in token-count records is not independent evidence of the returned model.
    """
    _check(harness)
    records = _records(stdout)
    result = {'success': False, 'error': None, 'observed_models': [],
              'identity_evidence': 'unavailable', 'model_calls': None,
              'tool_calls': None, 'usage': None}
    if harness == 'zenloop':
        if len(records) != 1:
            raise ValueError('expected one Zenloop result')
        record = records[0]
        result.update(success=record.get('stop_reason') == 'complete' and not record.get('error'),
                      error=record.get('error'), model_calls=record.get('model_calls'),
                      tool_calls=record.get('tool_calls'), usage=record.get('usage'))
        return result
    models = set()
    if harness == 'pi':
        messages = [r['message'] for r in records
                    if r.get('type') == 'message_end' and r.get('message', {}).get('role') == 'assistant']
        settled = [r for r in records if r.get('type') == 'agent_settled']
        result['success'] = bool(settled and not settled[-1].get('aborted') and messages
                                 and messages[-1].get('stopReason') == 'stop')
        errors = [m.get('errorMessage', m.get('stopReason')) for m in messages
                  if m.get('stopReason') in ('error', 'aborted')]
        result['error'] = '; '.join(str(e) for e in errors) or None
        result['model_calls'] = len(messages)
        result['tool_calls'] = sum(r.get('type') == 'tool_execution_start' for r in records)
        totals = {'input_tokens': 0, 'output_tokens': 0, 'cached_input_tokens': 0, 'cache_write_tokens': 0}
        have_usage = bool(messages) and all(isinstance(m.get('usage'), dict) for m in messages)
        for message in messages:
            if message.get('model'):
                models.add(message['model'])
            usage = message.get('usage', {})
            totals['input_tokens'] += usage.get('input', 0) + usage.get('cacheRead', 0) + usage.get('cacheWrite', 0)
            totals['output_tokens'] += usage.get('output', 0)
            totals['cached_input_tokens'] += usage.get('cacheRead', 0)
            totals['cache_write_tokens'] += usage.get('cacheWrite', 0)
        result['usage'] = totals if have_usage else None
    else:
        messages = [r['message'] for r in records if r.get('type') == 'assistant' and isinstance(r.get('message'), dict)]
        final = [r for r in records if r.get('type') == 'result']
        if final:
            record = final[-1]
            result.update(success=record.get('subtype') == 'success' and not record.get('is_error'),
                          error=record.get('errors') or (record.get('subtype') if record.get('is_error') else None),
                          usage=record.get('usage'))
            models.update(record.get('modelUsage', {}).keys())
        unique = {}
        for index, message in enumerate(messages):
            unique[message.get('id', index)] = message
            if message.get('model') and message['model'] != '<synthetic>':
                models.add(message['model'])
        result['model_calls'] = len(unique)
        result['tool_calls'] = sum(b.get('type') == 'tool_use'
                                   for m in unique.values() for b in m.get('content', []))
    result['observed_models'] = sorted(models)
    if models:
        result['identity_evidence'] = 'native_cli_events'
    return result
