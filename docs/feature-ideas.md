# Feature ideas: agent forks and compiled skills

Status: working outline, pending detailed discussion. Discuss Fork first, then
compiled skills. These are separate feature tracks, not an implementation spec.

## 1. Fork API

- Create a new agent by copying an existing agent's configuration and conversation.
- Leave the fork idle until explicitly started.
- Decide ownership, parent/child relationships, lifecycle behavior, and API shape
  during the detailed discussion.

Existing context: `Session.Spawn` already prepares children from declared recipes
without starting model work. Fork is intended to copy an existing conversation;
its relationship to Spawn remains to be designed.

## 2. Skills compiled into a binary

- Package skill instructions, resources, and executable code into a binary.
- Run without deploying separate skill files. Other runtime filesystem use is
  allowed; eliminating all filesystem access is not a requirement.
- Decide packaging, execution, and how agents discover and invoke bundled skills
  during the detailed discussion.

Existing context: skill definitions currently identify a `SKILL.md` path, and
`load_skill` reads instructions through the session filesystem.
