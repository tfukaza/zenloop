---
slug: harness/workflow-review
---

# Three-reviewer workflow

Set up a workflow that runs an implementer, reviews the patch from three angles in parallel, and asks the implementer to revise it when a review fails. The workflow stops when all three reviewers approve or when it reaches the round limit.

## Prepare the project

You need a working [Code CLI](../01-quickstart.md) and a model configured in the project's defaults. Save an agent named `implementer` under `.zenloop/agents/` with instructions to make code changes and summarize the patch. Save this reviewer as `.zenloop/agents/reviewer.md`:

```markdown
---
name: reviewer
description: Reviews a proposed patch
output_schema:
  type: object
  properties:
    approved: {type: boolean}
    findings: {type: string}
  required: [approved, findings]
  additionalProperties: false
---

Review the patch from the angle requested. Explain your findings and approve when no changes are needed.
```

The workflow provides `patch` to each reviewer and passes their previous verdicts to the implementer.

## Define the workflow

Save this file as `.zenloop/workflows/review.yaml`. Each parallel branch reads the same patch. The next round can use their completed results. The first round omits bindings from `previous`.

```yaml
version: 1
kind: Workflow
name: review
inputs: {assignment: null}
steps:
  - name: rounds
    repeat:
      limit: 3
      steps:
        - name: implement
          invoke:
            definition: agent:implementer
            reuse: implementer
            instruction: Implement or revise the change, then summarize it.
            inputs:
              assignment: inputs.assignment
              correctness: previous.review.steps.correctness.output
              coverage: previous.review.steps.coverage.output
              maintainability: previous.review.steps.maintainability.output
        - name: review
          parallel:
            - name: correctness
              invoke:
                definition: agent:reviewer
                instruction: Review the change for correctness.
                inputs: {patch: steps.implement.text}
            - name: coverage
              invoke:
                definition: agent:reviewer
                instruction: Review the change for gaps in test coverage.
                inputs: {patch: steps.implement.text}
            - name: maintainability
              invoke:
                definition: agent:reviewer
                instruction: Review the change for maintainability.
                inputs: {patch: steps.implement.text}
      until:
        all:
          - {value: steps.review.steps.correctness.output.approved, equals: true}
          - {value: steps.review.steps.coverage.output.approved, equals: true}
          - {value: steps.review.steps.maintainability.output.approved, equals: true}
output: {patch: steps.rounds.steps.implement.text}
```

## Run the review

From the project directory, run:

```sh
zlc run --workflow review -p 'Fix the failing tests' --save --json
```

A successful run prints one JSON result with the final implementation summary under `output.patch`. If it exhausts three rounds, `zlc` exits with status 2. Use `zlc runs list` to find the saved run and `zlc runs inspect RUN_ID` to inspect it. For hosted runs and other exit codes, see the [CLI reference](../03-reference/01-cli.md#run-a-workflow).
