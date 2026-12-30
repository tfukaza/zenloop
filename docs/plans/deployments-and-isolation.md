# Deployments and isolation

## Deployment qualification follow-ups

The five original demonstrations have runnable recipes. The
[deployment plan](../.archive/deployment-demos.md) links to their guides.

- Run opt-in Anthropic and private-GitHub checks for the
  [Agentgateway](../examples/deployment/agentgateway/README.md) and
  [OpenShell](../examples/deployment/openshell/README.md) demos. Record native
  inference, supported token counting, and the repository operation separately.
  The local scripted runs used a deterministic upstream.
- Extend native gateway coverage to the other provider protocols in the
  [credential proxy design](../.archive/credential-proxy-plan.md#implementation-sequence).
  Record replay, supported counting behavior, and credential rotation and
  revocation on each qualified combination.
- Extend platform and deployment coverage. Record Linux amd64 alongside the
  documented local macOS/arm64 results. Review Podman, Kubernetes, and VM
  runtimes independently of Docker.
- Close outstanding enforcement and failure-handling checks from the recipe
  reports, including OpenShell TLS and service outages and the limits of both
  recipes' network-boundary qualification.
- Evaluate external secret-manager integration for the trusted gateway where
  deployment requirements call for it.

## Isolation and interoperability follow-ups

- Design an explicit launcher for whole-agent processes that need separate OS
  access policies. Select a deployment backend and define provisioning,
  workspace ownership, resource limits, and cleanup at that boundary.
- Qualify worker-only OpenShell placement. Evaluate fresh-per-invocation
  workers and managed VM or dedicated-machine provisioning separately from
  the current externally provisioned worker protocol.
- Evaluate alternate command isolation backends, including Podman or native OS
  controls. Use the existing
  [sandbox evaluation](../../sdk/tool/sandbox/README.md#evaluated-alternatives)
  as a starting point.
- Explore a greenfield Bassfish design and A2A interoperability when there is a
  concrete cross-framework use case. Decide transport, lifecycle ownership,
  persistence, and task mapping as part of that design.
- Revisit OAuth import and additional credential stores against actual
  deployment needs. See [gateway qualification](#deployment-qualification-follow-ups)
  for trusted secret-manager evaluation.

See the [tiered isolation design](../.archive/isolation-architecture.md) and
[original security notes](../.archive/security-todo.md) for background. The
[tool worker test design](../.archive/tool-worker-test-design.md) records the
original protocol and deployment acceptance criteria.
