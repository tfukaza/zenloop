# Add a skill

Give the skill a name, a description, and an instruction file. Register that definition on the agent before opening its session. The example assigns a review checklist and asks the agent to load it during a review.

From the repository root, set `OPENAI_API_KEY` and run the example. It makes a real model request.

```sh
go run ./sdk/examples/guide-skills
```

Use the checklist as a starting point for another file-backed skill. For a skill you ship with a Go program, follow the bundled registration reference.

[Skill example source](../../sdk/examples/guide-skills/main.go) · [Checklist](../../sdk/examples/guide-skills/SKILL.md) · [Skill registration reference](bundled-skills.md)
