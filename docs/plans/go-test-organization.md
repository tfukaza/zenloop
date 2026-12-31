# SDK package boundary audit

This audit covers the SDK module and checks Code, examples, deployments, and
experiments for SDK imports. The file inventory records the checkout before
the extractions described below.

Go enforces `internal/` as an import boundary. An importer must share the path
prefix above the `internal` directory. For example, `sdk/provider/internal/wire`
is available under `sdk/provider/`. Even ZenLoop Code, in the same repository,
cannot import `sdk/internal/`. Exported names in an internal package remain
available to its permitted callers. [Go command reference](https://pkg.go.dev/cmd/go#hdr-Internal_packages)

## How to read the recommendations

The inventory covers 82 Go packages and 426 files across 102 SDK directories,
including the SDK root. It includes tests, generated files, assets, and sources
for other platforms. The recommendations use the [public ADK reference](../public/adk/03-reference/05-go-packages.md),
handwritten guides, runnable examples, exported types that cross package
boundaries, and in-repository imports. A package showing up in the generated
reference is evidence that it is visible today. The guides and examples help
identify which APIs developers are expected to use.

- **Public SDK** means an application or extension author imports the package,
  or its types are part of a supported SDK contract.
- **Shared, review later** means another module uses the package today. Keep
  the import available for this cleanup and decide separately whether it is a
  supported utility or a dependency to remove.
- **Internal** means a private implementation or fixture with a known owner.
  Prefer the smallest parent subtree that contains its callers.
- **Command, example, or asset** means a supported entry point, fixture,
  document, or generated artifact. Its location follows its role or owner.

The import scan covers files in the checkout, including tagged Go files.
External consumers beyond the repository were outside the audit. Treat moving
an existing importable package under `internal/` as a breaking API decision.

## Package recommendations

| Package or family | What it does today | Recommendation |
| --- | --- | --- |
| `sdk` | Agent definitions, sessions, tasks, callbacks, history, persistence contracts, and runtime coordination. | Public SDK. Extract cohesive implementation details behind the existing entry points. |
| `sdk/agentctx`, `sdk/capability` | Agent metadata and parameters passed to callbacks and tools, plus capability policy and update types. | Public SDK. Callers construct these values and read them in hooks. |
| `sdk/model` | Model bindings, requests, messages, results, usage, prepared requests, and provider extension interfaces. | Public SDK. Hosts and provider adapters use the contracts. Keep replay mechanics private within their owning packages. |
| `sdk/provider`, `sdk/credential` | Provider connections, gateways, API errors, and credential configuration and resolution. | Public SDK. SDK applications configure clients and authentication with these packages. |
| `sdk/provider/{anthropic,google,inception,openai,openrouter,typesafe}` | Constructors, model settings, and adapters for the documented provider APIs. | Public SDK. Clients and typed options are explicit host choices. |
| `sdk/provider/internal/{chatcompletions,conversation,wire}` | Shared request and response handling, history projection, and HTTP transport implementation. | Keep internal to the provider subtree. |
| `sdk/provider/internal/{conformance,providertest}` | Provider contract tests and their HTTP and credential fixtures. | Keep internal to the provider subtree. |
| `sdk/tool` | Tool interface, typed invocation context, results, registration, validation, and execution contracts. | Public SDK. Keep the documented authoring and registration APIs public. Registry bookkeeping and schema compilation belong to the implementation. |
| `sdk/tool/{background,files,shell}` | Ready-to-register tools for background work, file operations, and shell commands. | Public SDK. Hosts choose and register these tools. Keep platform and backend helpers with their owners. |
| `sdk/tool/sandbox`, `sdk/tool/sandbox/docker` | Sandbox interfaces, tool configuration, and the Docker adapter. | Public SDK. Hosts choose isolation and its implementation. |
| `sdk/tool/sandbox/internal/{runner,wire}`, `sdk/toolworker/internal/wire` | Sandbox runner and DTOs, plus private worker protocol and generated transport messages. | Keep internal to their respective subtrees. |
| `sdk/toolworker` | Server, transport configuration, and host proxies for remote tool calls. | Public SDK. Applications can run their own worker. |
| `sdk/mcp`, `sdk/mcp/catalog` | MCP connections and transport-independent tool catalogs. | Public SDK. Hosts call `mcp.Connect` and consume catalogs. Keep transport and translation details private within their owners. |
| `sdk/skill` | Skill definitions, loading, discovery, and generated load and script tools. | Public SDK. Hosts supply skill sources and can register or bundle skills. |
| `sdk/workspace`, `sdk/resource` | Session filesystem and read-only resource namespaces surfaced through `tool.Context`. | Public SDK. Filesystem scoping and platform-specific opening are implementation details. |
| `sdk/messaging`, `sdk/messaging/embedded`, `sdk/messaging/tools` | Broker contracts, the embedded broker implementation, and tools for agent messaging. | Public SDK. Hosts can supply a broker or use the embedded one and wire in the tools. |
| `sdk/work`, `sdk/workflow`, `sdk/compaction` | Work handles and controllers, team and workflow definitions and execution, and optional compaction policy. | Public SDK. Hosts define workflows and opt into these capabilities. |
| `sdk/tracing`, `sdk/tracing/{jsontrace,oteladapter}` | Trace contracts, JSON output, and OpenTelemetry adapters. | Public SDK. Hosts configure sinks and exporters. |
| `sdk/wordid` | Readable ID generation, prefixing, reservations, and the allocator interface in `tool.Context.IDs`. | Public contract today. Keep importable for the tool API and Code broker; extract SDK-specific authority selection separately. |
| `sdk/httpbody` | Bounded HTTP response reading shared by provider transport and the Code broker client. | Keep importable as cross-module infrastructure. SDK-internal visibility would exclude the Code client. |
| `sdk/messaging/messagingtest`, `sdk/tool/tooltest` | Broker contract checks and deterministic tool test fixtures. Code and SDK tests import them. | Keep importable as reusable test packages for hosts and implementations. |
| `sdk/internal/{jsonsnapshot,toolschema}` | Shared JSON snapshotting and schema compiler helpers. | Keep internal to the SDK. |
| `sdk/cmd/zenloop-toolgen`, `sdk/tool/sandbox/cmd/zenloop-sandbox` | Tool adapter generator used by documented `go:generate` directives and the sandbox runner executable. | Keep the command paths. Generator discovery, rendering, and runner internals are implementation details. |
| `sdk/examples/**` | Runnable guides, deployment demos, and supporting resources. | Keep runnable entry points accessible. Provider demo helpers and worker demo identity helpers already live in example-scoped `internal/` directories. |

### What the tool documentation commits to

The [tool authoring guide](../public/adk/03-reference/01-capabilities/01-tools.md)
teaches developers to implement `Run(tool.Context, Input)`, generate a
`tool.Tool` adapter, and register it through `Agent.Tools` or
`Agent.DeferredTools`. It also documents `tool.Definition` customization and
per-request descriptions. The [runnable example](../../sdk/examples/tools/main.go)
exercises that public path. The [worker guide](../public/adk/03-reference/03-runtime/12-worker-execution.md)
similarly commits to host and worker APIs in `sdk/toolworker`. Its protobuf
bindings remain a private implementation.

These are file-level distinctions within a public package:

| File | Today | Recommendation |
| --- | --- | --- |
| `tool/tool.go` | Tool authoring types and result contracts. | Keep public. |
| `tool/registry.go` | Registry API, schema freezing, validated lookup and execution. | Keep the registry API public. Keep registration and validation mechanics private; extract helpers only if that gives them a clearer owner. |
| `tool/schema.go` | Argument decoding, schema derivation, and JSON validation used by tool adapters. | Keep entry points used by generated adapters. Private derivation and validation helpers can stay unexported or move behind the existing internal schema boundary. |
| `internal/toolschema/schema.go` | Schema compilation shared by the generator, tool registry, and MCP tooling. | Keep internal. |
| `toolworker/internal/wire/worker.proto` and generated Go files | Messages and stubs for the worker protocol. | Keep with the private wire package and regeneration script. |

## Implemented SDK package boundaries

- [Identity](../../sdk/internal/identity/) chooses the process-local, broker,
  and durable authorities. The session owns admission checks, cancellation,
  and in-flight shutdown tracking.
- [Prompt rendering](../../sdk/internal/prompt/) assembles rendered system
  guidance and escapes text. Request preparation still owns callback ordering,
  catalog revisions, and tool selection.
- [Agent phases](../../sdk/internal/lifecycle/state.go) describe each agent's lifecycle.
  [Session lifecycle](../../sdk/lifecycle.go) owns completion signals, child
  joins, checkpoint writes, and resource cleanup.
- [Tool replay](../../sdk/internal/toolreplay/) tracks provider tool
  declarations, updates, replay positions, and which deferred tools were
  exposed. The runtime selects retained messages and stores the replay state
  in their checkpoints.
- [Workspace views](../../sdk/internal/view/workspace.go) own shared path
  reservations, scope ordering, and per-agent view caching. The runtime
  supplies the selected definitions and skills for each agent.
- [Tool schemas](../../sdk/internal/toolschema/) include both derivation and
  compilation. Application code uses the public tool schema and registry APIs.

## Open decisions

The runtime owns context edits, checkpoint commits, and the points at which it
flushes the transcript. These steps determine when accepted input and task
results become visible and which failures the runtime reports. The
[implemented SDK directory plan](../.archive/sdk-directory-organization.md) maps the current file
families to packages and test suites while keeping those transaction boundaries
with the runtime.

### Acceptance checks for implementation

Keep the tool generator, handwritten examples, and consumer imports working.
Compare test and benchmark discovery before and after each move. Run
`go test -race ./sdk/...` and `go vet ./sdk/...`, then check Code as an SDK
consumer. Preserve OS and build-tag coverage in the CI matrix. Re-run generator
checks when the ownership of generated adapters or protocol files changes.

## File-by-file inventory

<details>
<summary>All 426 SDK files</summary>

Every tracked or non-ignored SDK file in the audited snapshot has one row.
Paths are relative to the repository root. The containing directories show the
original package and asset layout. The descriptions name representative
declarations or test cases, with runtime entry files described by behavior.
A test, fixture, or asset follows its owner. A public package can contain
private implementation files.

| File | What it does today | Proposed placement |
| --- | --- | --- |
| `sdk/README.md` | SDK internals overview and prompt and context research. | Keep with owner |
| `sdk/admission.go` | Validates input and admits or starts tasks under the runtime locks. | SDK package |
| `sdk/admission_states_test.go` | Cases `TestAdmissionByAgentState`, `TestObservedStatusByAgentState`, `TestChildStartParentGate` plus 2 more. | Test with owner |
| `sdk/agent.go` | Defines public agent configuration and binds a configured agent to a session. | SDK package |
| `sdk/agent_lifecycle_test.go` | Cases `TestIdleAgentWakesWithItsExistingConversation`, `TestDeleteIdleAgentReleasesStateAndRejectsStaleAdmission`, `TestDeleteSubtreeCancelsOwnedWorkAndPreservesSibling` plus 10 more. | Test with owner |
| `sdk/agent_snapshot.go` | Builds agent, task, and work snapshots for callers. | SDK package |
| `sdk/agent_test.go` | Cases `TestConversationAndToolRecovery`, `TestBoundedConcurrencyAndStableResults`, `TestTerminalFailures` plus 7 more. | Test with owner |
| `sdk/agent_tool.go` | Runs compiled agents as tools and projects their results. | SDK package |
| `sdk/agent_tree.go` | Exposes parent, child, and work lookup over the session tree. | SDK package |
| `sdk/background.go` | Tracks asynchronous work, limits, completion, and teardown. | SDK package |
| `sdk/background_test.go` | Cases `TestBackgroundToolCompletesAndResumesIdleAgent`, `TestSpawnRetainsChildAndDeliversResult`, `TestBackgroundCapacityAndWaitCancellation` plus 13 more. | Test with owner |
| `sdk/builtin_tools.go` | Defines runtime-owned tools for agents and background work. | Private, keep in SDK |
| `sdk/callbacks.go` | Declares host hooks and the data they receive. | SDK package |
| `sdk/checkpoint.go` | Declares checkpoint data, sink contracts, and restore input. | SDK package |
| `sdk/checkpoint_commit.go` | Collects and commits runtime state to the checkpoint sink. | Private, keep in SDK |
| `sdk/checkpoint_restore.go` | Rebinds and restores agents and their retained runtime state. | Private, keep in SDK |
| `sdk/checkpoint_test.go` | Cases `TestCheckpointRestoresReplayImagesAndIdentities`, `TestCheckpointFailureRejectsInputBeforeExecution`, `TestCheckpointBindsEffectiveConfiguration` plus 1 more. | Test with owner |
| `sdk/context_editor.go` | Implements scoped history mutations and their commit boundaries. | SDK package |
| `sdk/context_lifecycle_test.go` | Cases `TestContextEditingPreservesOrderAndPartialChanges`, `TestContextEditReservesAgentAndShutdownJoinsCallback`, `TestContextPreparationNoticesAreRequestLocal` plus 10 more. | Test with owner |
| `sdk/context_scope_test.go` | Cases `TestContextScopeValidatesAfterPendingMutation`, `TestExpiredEditorReleasesOwnerAndContext`, `TestReplaceWritesOneMutationBeforeChangingHistory` plus 3 more. | Test with owner |
| `sdk/context_window.go` | Exposes retained context messages, units, and tool exposures. | SDK package |
| `sdk/deferred_tools_test.go` | Cases `TestDeferredNativeBatchBoundaryAndPersistence`, `TestDeferredSearchPaginationAtomicLoadingAndPolicy`, `TestDeferredCatalogSnapshotAndIsolation` plus 7 more. | Test with owner |
| `sdk/definition.go` | Validates and freezes definitions, tools, capabilities, and subagent graphs. | Private, keep in SDK |
| `sdk/definition_graph_test.go` | Cases `TestPreparedDefinitionGraphOwnership`. | Test with owner |
| `sdk/definition_test.go` | Cases `TestStaticPromptAndCallbackPrecedence`, `TestDefinitionIsSnapshottedAtConstruction`, `TestSessionRequiresRootAndModel` plus 6 more. | Test with owner |
| `sdk/delivery.go` | Gates, formats, commits, and traces message delivery. | SDK package |
| `sdk/delivery_controls_test.go` | Cases `TestDeliverPendingCommitsOneBatchWithoutStartingTask`, `TestDeliveryLimitsAreSeparateFromLocalOperationLimits`, `TestDeliveryDefaultsAndConstructionValidation` plus 14 more. | Test with owner |
| `sdk/delivery_scheduling_test.go` | Cases `TestDisabledIdleWakeupPreservesActiveUrgentAndNormalBoundaries`, `TestIdleDeferralPreservesArrivalDuringCallback`, `TestShouldWakeSuppressesAdmissionButNotExplicitDelivery` plus 11 more. | Test with owner |
| `sdk/delivery_test.go` | Cases `TestFormatDeliveryPreservesContentAndByteLimit`, `TestOversizedFormattedDeliveryRetainsQueueAndHistory`, `BenchmarkFormatDelivery` plus 1 more. | Test with owner |
| `sdk/errors.go` | Defines runtime errors shared by the public API and implementation. | SDK package |
| `sdk/go.mod` | SDK module identity, Go version, and dependencies. | Keep with owner |
| `sdk/go.sum` | SDK module dependency checksums. | Keep with owner |
| `sdk/hibernation.go` | Releases idle conversation memory and reloads it on demand. | SDK package |
| `sdk/hibernation_test.go` | Cases `TestHibernationReadsWithoutLoadingAndWakesOnce`, `TestHibernationRetainsAcceptedInputAfterReadFailure`, `TestHibernatedParentWakesOnlyForItsConversation` plus 2 more. | Test with owner |
| `sdk/history.go` | Reads retained history and manages the request history boundary. | SDK package |
| `sdk/identity.go` | Chooses an ID authority, coordinates cancellation, and exposes Session.NewID. | Split authority selection into internal/identity; keep the Session method with the runtime. |
| `sdk/identity_test.go` | Cases `TestAgentIdentityAndContinuationAreRetained`, `TestReadableAgentIdentitySurvivesUpdatesAndFollowup`, `TestReadableSiblingIdentitiesAndParentReferences` plus 6 more. | Keep runtime identity scenarios with SDK; add focused policy cases beside the extraction. |
| `sdk/image_input_test.go` | Cases `TestImageInputDefaultOffAndRetained`, `TestImageInputToggleRetainsHistory`, `TestCallbackImagesAreGated` plus 2 more. | Test with owner |
| `sdk/lifecycle.go` | Coordinates session cancellation, shutdown, deletion, and subtree cleanup. | Keep with the agent phases and runtime locks. |
| `sdk/lifecycle_callbacks_test.go` | Cases `TestLifecycleCallbackOrderAndSnapshots`, `TestLifecycleGateFailures`, `TestAfterModelObservesProviderAndValidationFailure` plus 11 more. | Test with owner |
| `sdk/lifecycle_cleanup_test.go` | Cases `TestCleanupFailureReachesTheEndedSubtreeAndTheSession`, `TestRootCloseRecordsCanceledWork`, `TestChildCloseRecordsCanceledWorkOnce` plus 5 more. | Keep checkpoint and child teardown scenarios with the runtime. |
| `sdk/lifecycle_fixture_test.go` | Test fixtures or helpers `modelStep`, `scriptedModel`, `newScriptedModel` plus 31 more. | Group lifecycle fixtures with lifecycle_tree_test.go in the SDK suite. |
| `sdk/lifecycle_test.go` | Cases `TestTeardownLeavesEndedSubtreeInOneTerminalCondition`, `TestTeardownJoinsCanceledWorkBeforeDone`, `TestCloseAndDeleteCombine` plus 4 more. | Keep shared-state scenarios with the runtime; move isolated tests with any extracted state owner. |
| `sdk/lifecycle_tree_test.go` | Test fixtures or helpers `lifecycleTree`, `openLifecycleTree`, `newPreparedTree` plus 5 more. | Group lifecycle fixtures with lifecycle_fixture_test.go in the SDK suite. |
| `sdk/managed_paths.go` | Builds agent-specific workspace rules from reserved and visible resource paths. | Review an SDK-internal rule builder if it can take values without session lock access. |
| `sdk/managed_paths_test.go` | Cases `TestToolsReadDefinitionSourcesButNotHostReservedPaths`, `TestHostReservationOutranksDefinitionSourceGrant`. | Test with owner |
| `sdk/mcp_attachment.go` | Binds MCP catalogs and tools to an agent configuration. | SDK package |
| `sdk/message_list.go` | Stores and validates ordered context entries and tool exchanges. | Keep private with context types and editors; review a coherent context owner later. |
| `sdk/messaging.go` | Binds agents to messaging and coordinates broker operations with the runtime. | SDK package |
| `sdk/model_request.go` | Runs prompt callbacks, resolves tools, and projects retained context into a model request. | Extract pure prompt assembly; keep callbacks and request orchestration in SDK. |
| `sdk/native_tool_loading_test.go` | Cases `TestHostedToolEvidenceIgnoresLocalMode`, `TestPortableDeferredDirectory`, `TestGoogleClientReloadsAfterRevocation` plus 10 more. | Test with owner |
| `sdk/observation_test.go` | Cases `TestQueuedMessageInspection`, `TestSessionSubscriptionLifecycle`, `TestSubscriptionCancellationDoesNotCancelSession`. | Test with owner |
| `sdk/observers.go` | Publishes session snapshots and invalidation events to subscribers. | SDK package |
| `sdk/operations.go` | Defines queued operations, receipts, and scheduling lanes. | SDK package |
| `sdk/operations_test.go` | Cases `TestOperationLanesAndBackgroundTaskBoundary`, `TestQueueBacklogAfterEditingAndInvalidPatch`, `TestPendingHandleCancellationAndTaskFailure` plus 3 more. | Test with owner |
| `sdk/performance_test.go` | Cases `BenchmarkContextValidation`, `BenchmarkPreparedRequest`, `BenchmarkTranscriptAppend` plus 2 more. | Test with owner |
| `sdk/prepared_tree_test.go` | Cases `TestPreparedSessionTreeWaitsForEveryChild`, `TestPreparedSessionTreeRecursesWithoutRestartingCompletedChildren`, `TestPreparedSessionTreeAdmissionIsAtomic` plus 2 more. | Test with owner |
| `sdk/prompt_callbacks_test.go` | Cases `TestDynamicPromptCallbackAndSnapshots`, `TestPromptErrorsAndCancellationPreventProviderCall`. | Test with owner |
| `sdk/prompt_composition_test.go` | Cases `TestPromptDefaultAndOptInIdentity`, `TestPromptCallbackCancellationStopsRequest`, `TestPromptWorkingDirectoryResolution` plus 7 more. | Keep callback and runtime cases in SDK; cover exact text in the prompt package. |
| `sdk/prompt_performance_test.go` | Cases `BenchmarkPromptComposition`. | Keep the full session prompt composition benchmark at the SDK level. |
| `sdk/prompt_preparation_test.go` | Cases `TestPreparedPromptRefreshAndOwnership`, `TestWorkEventPayloadOwnership`, `TestBackgroundNoticeRetainsOnlyRunningWork`. | Keep composed request and state tests in SDK; move pure renderer cases with their owner. |
| `sdk/prompt_text.go` | Escapes text interpolated into runtime prompts. | Move to internal/prompt with the renderer. |
| `sdk/provider_mcp.go` | Binds provider-native MCP capabilities and continuation behavior. | Private, keep in SDK |
| `sdk/provider_mcp_test.go` | Cases `TestProviderMCPAssignmentAndPolicy`, `TestProviderMCPContinuationPreservesReplay`, `TestProviderMCPBindingIncludesReplayProtocol`. | Test with owner |
| `sdk/reload.go` | Reloads runtime configuration and applies the resulting agent update. | SDK package |
| `sdk/resources.go` | Builds the resource view available to an agent and its tools. | Private, keep in SDK |
| `sdk/resources_test.go` | Cases `TestDispatcherRequiresExplicitSelectionAndCompiledScripts`, `TestCompiledScriptUsesOuterCallAndBusinessArguments`, `TestDocsReloadIsPerAgentAndFileContentsStayLive` plus 11 more. | Test with owner |
| `sdk/result_content_test.go` | Cases `TestToolContentThroughNativeHooksAndBackground`, `TestBridgeUsesRegisteredExecutionPolicy`, `TestBackgroundCompletionRetainsPartialContentInHistoryAndTranscript`. | Test with owner |
| `sdk/runtime_catalog.go` | Computes catalog facts and commits their revisions into retained context. | Keep revisions and commits in SDK; share pure rendering helpers with internal/prompt. |
| `sdk/runtime_context.go` | Defines typed runtime records and attaches them to context messages. | SDK package |
| `sdk/runtime_events.go` | Defines runtime event names and tracing attributes. | Private, keep in SDK |
| `sdk/scheduler.go` | Coordinates readiness, pending work, delivery, and agent execution. | SDK package |
| `sdk/scheduler_bench_test.go` | Cases `BenchmarkScheduler`. | Test with owner |
| `sdk/scheduler_internal_test.go` | Cases `TestSchedulableLocked`, `TestInterruptionReason`. | Test with owner |
| `sdk/scheduler_test.go` | Cases `TestPreparedChildWorkWaitsForItsFirstTask`, `TestHaltedAgentsLeaveMessagesUnread`, `TestHaltedAgentsRecordLateBackgroundResults` plus 8 more. | Test with owner |
| `sdk/session.go` | Defines the public session API and constructs or restores the shared runtime. | SDK package |
| `sdk/session_files_test.go` | Cases `TestSessionFilesystemAndToolContext`, `TestSessionCloseJoinsToolsBeforeClosingFilesystem`, `TestSessionFilesUsesDirectoryPathUntilClose`. | Test with owner |
| `sdk/session_runtime_internal_test.go` | Cases `TestOperationBatchFlushFailurePreservesAcceptedHandles`, `TestBrokerTranscriptFailureRetainsDeliveryAndCloseIsIdempotent`, `TestCapacityBlockedScheduling` plus 3 more. | Test with owner |
| `sdk/session_wait_test.go` | Cases `TestSessionWaitKeepsIdleAgentAvailable`, `TestSessionShutdownWithoutClose`, `TestRootTaskEndJoinsSharedCleanup` plus 8 more. | Test with owner |
| `sdk/structured_output.go` | Validates and records structured result submissions. | Private, keep in SDK |
| `sdk/structured_output_test.go` | Cases `TestStructuredResultCompletesAndReplays`, `TestStructuredResultCorrections`, `TestStructuredResultCompletionChecks` plus 7 more. | Test with owner |
| `sdk/subagents.go` | Creates, binds, and supervises child agents and forks. | SDK package |
| `sdk/subagents_test.go` | Cases `TestSubagentDefinitionGraphs`, `TestSubagentMetadataSnapshotsAndRootRun`, `TestSubagentDefinitionValidation` plus 7 more. | Test with owner |
| `sdk/system_notice.go` | Registers and renders per-task or per-agent system notices. | SDK package |
| `sdk/task.go` | Defines task handles, status, results, and cancellation. | SDK package |
| `sdk/task_end_test.go` | Cases `TestTaskEndContinuationIsOneRequestAndSnapshotsAreOwned`, `TestTaskEndDecisionsAndLimits`, `TestTaskEndGateBypassesTerminalFailures` plus 3 more. | Test with owner |
| `sdk/tool_binding_test.go` | Cases `TestSharedAgentToolBindsIndependentTargetsAndPreservesPreparation`, `TestCapabilityUpdatesKeepToolExecutionCostStable`, `BenchmarkToolAfterCapabilityUpdates` plus 16 more. | Test with owner |
| `sdk/tool_discovery.go` | Finds and selects deferred tools allowed for the current agent. | Private, keep in SDK |
| `sdk/tool_execution.go` | Runs tool calls through runtime policy, concurrency limits, and callbacks. | Private, keep in SDK |
| `sdk/tool_exposure.go` | Tracks tool definitions needed across retained model turns. | Private, keep in SDK |
| `sdk/tool_loading.go` | Loads selected deferred tools and plans native tool updates. | Private, keep in SDK |
| `sdk/tool_session.go` | Binds native tool protocol choices to a session. | Private, keep in SDK |
| `sdk/trace_fixture_internal_test.go` | Test fixtures or helpers `traceObservation`, `eventProcessor`, `eventProcessor.OnEvent` plus 3 more. | Test with owner |
| `sdk/trace_fixture_test.go` | Test fixtures or helpers `traceObservation`, `eventProcessor`, `eventProcessor.OnEvent` plus 3 more. | Test with owner |
| `sdk/tracing.go` | Projects shared runtime events into trace attributes and spans. | Private, keep in SDK |
| `sdk/tracing_runtime_test.go` | Cases `TestTracingRuntimeBackgroundOutlivesTaskAndJoinsBeforeTraceEnd`, `TestToolQueueDelayEndsBeforeExecution`, `TestChildCompletionJoinsNativeTerminalCallbacks` plus 1 more. | Test with owner |
| `sdk/transcript.go` | Records runtime messages, accounting, and structural edits on disk. | Private, keep in SDK |
| `sdk/transcript_records_test.go` | Cases `TestTranscriptFlushFailurePreservesAcceptedEdits`, `TestTranscriptFailureKeepsEarlierEdits`, `TestTranscriptFailurePreservesCompletedModelAccounting` plus 7 more. | Test with owner |
| `sdk/transcript_test.go` | Cases `TestTranscriptRecordsOriginalsAndStructuralEdits`. | Test with owner |
| `sdk/turn.go` | Coordinates one model and tool execution cycle under the current task. | Private, keep in SDK |
| `sdk/turn_events_test.go` | Cases `TestTurnEndFollowsForegroundBatchAndPrecedesReview`, `TestTurnEndForStartedModelFailures`, `TestTurnEndDoesNotWaitForBackgroundExecution` plus 2 more. | Test with owner |
| `sdk/update.go` | Applies configuration updates and maintains runtime state consistency. | SDK package |
| `sdk/update_test.go` | Cases `TestUpdatePreservesInFlightTask`, `TestPartialUpdatesAndOwnership`, `TestConfigureOverridesAreEphemeralAndReentrant` plus 11 more. | Test with owner |
| `sdk/zz_tools_gen.go` | Generated adapters for the runtime-owned tools. | Keep generated output with its declarations. |
| `sdk/agentctx/context.go` | Defines `AgentParameters`, `AgentParameters.Clone`, `Session` plus 4 more. | Public package |
| `sdk/capability/capability.go` | Defines `Rules`, `Policy`, `Update` plus 8 more. | Public package |
| `sdk/capability/capability_test.go` | Cases `TestMergePreservesConfigurationAndOwnership`. | Test with owner |
| `sdk/cmd/zenloop-toolgen/discover.go` | Implementation helpers `conditionalSuffix`, `buildDependent`, `discover` plus 4 more. | Command |
| `sdk/cmd/zenloop-toolgen/fixtures_test.go` | Test fixtures or helpers `typedToolsFixture`, `secondToolFixture`, `invalidSignatureFixture` plus 4 more. | Test with owner |
| `sdk/cmd/zenloop-toolgen/generate.go` | Implementation helpers `generate`, `isRaw`, `literal`. | Command |
| `sdk/cmd/zenloop-toolgen/generator_test.go` | Cases `TestMain`, `TestGenerateMissingOutputsAndRuntimeContracts`, `TestCheckAndBootstrapStaleOutput` plus 9 more. | Test with owner |
| `sdk/cmd/zenloop-toolgen/main.go` | Executable entry point and helpers `toolPath`, `marker`, `declaration` plus 1 more. | Command |
| `sdk/cmd/zenloop-toolgen/metadata_test.go` | Cases `TestToolMetadataUsesPackageStringConstantExpressions`, `TestToolMetadataRejectsMissingOrInvalidConstantPairs`, `TestGoCommentsDoNotAffectConstantToolMetadata` plus 4 more. | Test with owner |
| `sdk/cmd/zenloop-toolgen/regressions_test.go` | Cases `TestGeneratedMethodCollisionInAnotherFile`, `TestLocalToolDependencyBootstrapsWithoutOutput`, `TestBootstrapDoesNotMaskActualPackageTypeErrors` plus 7 more. | Test with owner |
| `sdk/cmd/zenloop-toolgen/schema.go` | Implementation helpers `rootSchema`, `derive`, `constraints` plus 2 more. | Command |
| `sdk/compaction/README.md` | Compaction policy, retention and context-window notes. | Keep with owner |
| `sdk/compaction/compaction.go` | Defines `Config`, `Compactor`, `New` plus 1 more. | Public package |
| `sdk/compaction/compaction_internal_test.go` | Cases `TestCompactionUsesOnlyOfferedDiscardIDs`, `TestRetentionSeparatesTaskControlFromConversation`, `TestHybridMeasurementRequiresUnchangedCompletePrefix` plus 15 more. | Test with owner |
| `sdk/compaction/compaction_test.go` | Cases `TestCompactSummaryCommitAndLogging`, `TestCompactionPreservesRequestOnlySuffix`, `TestCompactionFailureLeavesOriginalWindow` plus 14 more. | Test with owner |
| `sdk/compaction/measurement.go` | Implementation helpers `estimate`, `estimateBytes`, `sameModel` plus 7 more. | Private, keep with owner |
| `sdk/compaction/retention.go` | Implementation helpers `retention`, `reduceRetention`. | Private, keep with owner |
| `sdk/compaction/runtime_context.go` | Implementation helpers `runtimeBaseline`, `isRuntimeControl`, `runtimeCandidate` plus 5 more. | Private, keep with owner |
| `sdk/compaction/summary.go` | Implementation helpers `instructions`, `attempt.summaryRequest`, `summaryDecision` plus 9 more. | Private, keep with owner |
| `sdk/compaction/tool_exposures.go` | Implementation helpers `toolExposures`, `toolExposures.candidateCount`, `foldToolExposures` plus 1 more. | Private, keep with owner |
| `sdk/compaction/tool_exposures_test.go` | Cases `TestCompactionFoldsClientSearchExposuresAndUsesExactCandidate`, `TestCompactionDefersRequiredNativeSearchWithoutRewritingHistory`, `TestCompactionSummarizesOptionalSignedExchange`. | Test with owner |
| `sdk/compaction/transcript.go` | Implementation helpers `transcript`, `transcriptReader`, `transcriptReader.Read` plus 5 more. | Private, keep with owner |
| `sdk/credential/authorization_test.go` | Cases `TestAuthorizeKeychainVerifiesUnattendedAccess`, `TestAuthorizeKeychainValidationAndCancellation`, `TestAuthorizeKeychainContextAndInvalidSecret` plus 1 more. | Test with owner |
| `sdk/credential/config.go` | Defines `Source`, `Callback`, `None` plus 7 more. | Public package |
| `sdk/credential/env.go` | Defines `EnvironmentVariables`. | Public package |
| `sdk/credential/env_test.go` | Cases `TestEnvironmentVariables`, `TestDefaultEnvironmentWithoutKeychain`, `TestEnv` plus 1 more. | Test with owner |
| `sdk/credential/key.go` | Defines `MaxBytes`, `Validate`. | Public package |
| `sdk/credential/key_test.go` | Cases `TestValidate`. | Test with owner |
| `sdk/credential/keychain.go` | Defines `KeychainStore`, `KeychainState`, `KeychainPresent` plus 10 more. | Public package |
| `sdk/credential/keychain_darwin.go` | Implementation helpers `macNativeKeychain`, `macKeychainGate`, `macInteractionAllowed` plus 3 more. Build constraint `darwin && cgo`. | Private, keep with owner |
| `sdk/credential/keychain_darwin_test.go` | Cases `TestMacInteractionPolicyRestored`, `TestMacCanceledGateNeverCallsNative`, `TestMacConcurrentWaiterCannotChangeInteractionPolicy`. Build constraint `darwin && cgo`. | Test with owner |
| `sdk/credential/keychain_linux.go` | Implementation helpers `platformKeychain`. | Private, keep with owner |
| `sdk/credential/keychain_other.go` | Implementation helpers `platformKeychain`. Build constraint `(!darwin && !linux) \|\| (darwin && !cgo)`. | Private, keep with owner |
| `sdk/credential/keychain_other_test.go` | Cases `TestUnavailableNativeKeychain`. Build constraint `(!darwin && !linux) \|\| (darwin && !cgo)`. | Test with owner |
| `sdk/credential/keychain_secretservice.go` | Implementation helpers `secretService`, `secretRoot`, `secretBus` plus 11 more. | Private, keep with owner |
| `sdk/credential/keychain_secretservice_test.go` | Cases `TestSecretServiceMetadataNeverReadsSecret`, `TestSecretServiceReadAndStore`, `TestSecretServiceRejectsLocksAndPrompts` plus 3 more. | Test with owner |
| `sdk/credential/keychain_smoke_test.go` | Cases `TestNativeKeychainSmoke`. | Test with owner |
| `sdk/credential/keychain_test.go` | Cases `TestKeychainLifecycleAndMetadata`, `TestKeychainErrorsAndCancellation`. | Test with owner |
| `sdk/credential/signing_darwin_test.go` | Cases `TestSignedKeychainContinuity`. Build constraint `darwin && cgo`. | Test with owner |
| `sdk/examples/background/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/bundled-skills/main.go` | Executable entry point and helpers `bundled`, `echo`, `echo.Definition` plus 6 more. | Example command |
| `sdk/examples/bundled-skills/docs/overview.md` | Document embedded in the bundled skill example. | Example asset |
| `sdk/examples/bundled-skills/files/references/guide.md` | Reference material embedded in the bundled skill example. | Example asset |
| `sdk/examples/callbacks/main.go` | Executable entry point and helpers `demoModel`, `demoModel.ModelID`, `demoModel.Generate` plus 1 more. | Example command |
| `sdk/examples/decisions/README.md` | Usage for the native decision model examples. | Example asset |
| `sdk/examples/decisions/openai/main.go` | Executable entry point and helpers `billingTool`, `billingTool.Definition`, `billingTool.Execute` plus 1 more. | Example command |
| `sdk/examples/decisions/typesafe/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/edit/main.go` | Executable entry point and helpers `demoModel`, `demoModel.ModelID`, `demoModel.Generate` plus 1 more. | Example command |
| `sdk/examples/first-agent/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/guide-skills/SKILL.md` | Sample skill instructions for the skill discovery example. | Example asset |
| `sdk/examples/guide-skills/main.go` | Executable entry point and helpers `checklistPath`, `run`. | Example command |
| `sdk/examples/history/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/identities/generate.go` | Tool adapter generation directive. | Generation with owner |
| `sdk/examples/identities/main.go` | Executable entry point and helpers `demoModel`, `demoModel.ModelID`, `demoModel.Generate` plus 5 more. | Example command |
| `sdk/examples/identities/zz_tools_gen.go` | Generated declarations `_`, `inspectIdentity.Definition`, `inspectIdentity.Execute`. | Generated with owner |
| `sdk/examples/images/main.go` | Executable entry point and helpers `inspector`, `inspector.ModelID`, `inspector.ImageInputFormats` plus 2 more. | Example command |
| `sdk/examples/mcp/main.go` | Executable entry point and helpers `demoModel`, `demoModel.ModelID`, `demoModel.Generate` plus 1 more. | Example command |
| `sdk/examples/messaging/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/messaging-agent/README.md` | Usage for the messaging agent example. | Example asset |
| `sdk/examples/messaging-agent/main.go` | Executable entry point and helpers `run`, `scriptedModel`, `scriptedModel.ModelID` plus 6 more. | Example command |
| `sdk/examples/progress/main.go` | Executable entry point and helpers `progressProcessor`, `progressProcessor.OnEvent`, `run`. | Example command |
| `sdk/examples/providers/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/providers/anthropic/main.go` | Executable entry point and command wiring. | Example command |
| `sdk/examples/providers/google/main.go` | Executable entry point and command wiring. | Example command |
| `sdk/examples/providers/inception/main.go` | Executable entry point and command wiring. | Example command |
| `sdk/examples/providers/internal/example/run.go` | Defines `Run`. | Internal |
| `sdk/examples/providers/openai/main.go` | Executable entry point and command wiring. | Example command |
| `sdk/examples/providers/openrouter/main.go` | Executable entry point and command wiring. | Example command |
| `sdk/examples/retained-team/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/structured/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/team/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/tools/generate.go` | Tool adapter generation directive. | Generation with owner |
| `sdk/examples/tools/main.go` | Executable entry point and helpers `run`, `ToFahrenheitName`, `ToFahrenheitDescription` plus 5 more. | Example command |
| `sdk/examples/tools/zz_tools_gen.go` | Generated declarations `ToFahrenheit.Definition`, `ToFahrenheit.Execute`. | Generated with owner |
| `sdk/examples/toolworker/Dockerfile` | Builds the tool-worker demonstration images. | Example asset |
| `sdk/examples/toolworker/Dockerfile.dockerignore` | Controls the tool-worker demo build context. | Example asset |
| `sdk/examples/toolworker/README.md` | Usage and deployment notes for the worker demo. | Example asset |
| `sdk/examples/toolworker/compose.yaml` | Runs the worker demo services together. | Example asset |
| `sdk/examples/toolworker/test_toolworker_demo.py` | Tests the worker demo runner. | Example asset |
| `sdk/examples/toolworker/toolworker_demo.py` | Starts and checks the worker demo. | Example asset |
| `sdk/examples/toolworker/cmd/agent/main.go` | Executable entry point and helpers `run`, `demoModel`, `demoModel.ModelID` plus 1 more. | Example command |
| `sdk/examples/toolworker/cmd/agent/main_test.go` | Cases `TestScriptChecksEveryToolResult`, `TestScriptRejectsFalseBoundaryEvidence`. | Test with owner |
| `sdk/examples/toolworker/cmd/devcert/main.go` | Executable entry point and helpers `provision`, `writePEM`. | Example command |
| `sdk/examples/toolworker/cmd/devcert/main_test.go` | Cases `TestDevelopmentIdentitiesHaveSeparateRoles`. | Test with owner |
| `sdk/examples/toolworker/cmd/worker/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/toolworker/internal/identity/identity.go` | Defines `Client`, `Server`. | Internal |
| `sdk/examples/tracing/main.go` | Executable entry point and helpers `scriptedModel`, `scriptedModel.ModelID`, `scriptedModel.Generate` plus 1 more. | Example command |
| `sdk/examples/update/main.go` | Executable entry point and helpers `run`. | Example command |
| `sdk/examples/workflow/main.go` | Executable entry point and helpers `reviewer`, `reviewer.ModelID`, `reviewer.Generate` plus 1 more. | Example command |
| `sdk/httpbody/read.go` | Reads up to a configured HTTP body limit and uses content length as a size hint. | Shared package |
| `sdk/httpbody/read_test.go` | Cases `TestReadBoundsAndUntrustedLength`, `TestReadFinalBytesAndError`, `TestReadGrowthAndHugeHint` plus 2 more. | Test with owner |
| `sdk/internal/jsonsnapshot/json.go` | Copies and normalizes owned JSON-compatible state. | Internal package |
| `sdk/internal/toolschema/schema.go` | Shared schema compilation and JSON Pointer handling behind the tool API. | Internal package |
| `sdk/mcp/connect.go` | Defines `ServerConfig`, `Client`, `Connect` plus 3 more. | Public package |
| `sdk/mcp/connect_test.go` | Cases `TestHTTPConnectAcquiresAllPagesAndValidatesBeforeRemoteInvocation`, `TestCanonicalNamesAreStableAndCollisionSafe`, `TestCancellationDoesNotReplayCallOrCloseSiblingSession` plus 14 more. | Test with owner |
| `sdk/mcp/content.go` | Implementation helpers `textualResult`, `mcpImagePart`. | Private, keep with owner |
| `sdk/mcp/execution_test.go` | Cases `TestModelChoiceWrapsComposedSchemaWithoutChangingBusinessBackground`, `TestNativeMCPBackgroundCallUsesSharedHooksAndWaitTool`, `TestUnloadedMCPCodeInvocationUsesSharedPolicyAndHooks` plus 6 more. | Test with owner |
| `sdk/mcp/helpers.go` | Implementation helpers `helperNames`, `helper`, `Client.supportsHelper` plus 3 more. | Private, keep with owner |
| `sdk/mcp/tool.go` | Implementation helpers `resultTypeInputRequired`, `unsafeName`, `canonicalName` plus 8 more. | Private, keep with owner |
| `sdk/mcp/transport.go` | Implementation helpers `maxResponseBytes`, `headerTransport`, `authenticateError` plus 13 more. | Private, keep with owner |
| `sdk/mcp/transport_internal_test.go` | Cases `TestCaptureReleaseRejectsLateCallsAndCancellationNotifications`. | Test with owner |
| `sdk/mcp/catalog/catalog.go` | Transport-independent MCP server and tool catalog contracts. | Public package |
| `sdk/messaging/messaging.go` | Defines `ErrUnsupported`, `ErrClosed`, `ErrUnregistered` plus 71 more. | Public package |
| `sdk/messaging/embedded/broker.go` | Defines `New`. | Public package |
| `sdk/messaging/embedded/broker_test.go` | Cases `TestTracingRecordsEveryMessagingEventKind`. | Test with owner |
| `sdk/messaging/embedded/channels.go` | Implementation helpers `channel`, `channel.info`, `agent.channelOperation` plus 14 more. | Private, keep with owner |
| `sdk/messaging/embedded/channels_internal_test.go` | Cases `TestUnsubscribeRemembersTransientDeletion`. | Test with owner |
| `sdk/messaging/embedded/channels_test.go` | Cases `TestChannelDefaultsOptionsAndSnapshots`, `TestConcurrentChannelCreation`, `TestChannelFanoutAndLateJoin` plus 16 more. | Test with owner |
| `sdk/messaging/embedded/embedded_test.go` | Cases `TestRegistrationAndConfig`, `TestOrderingAndReadBudgets`, `TestSaveOutcomeAndSnapshots` plus 20 more. | Test with owner |
| `sdk/messaging/embedded/inbox.go` | Implementation helpers `agent`, `agent.ID`, `agent.Notifications` plus 19 more. | Private, keep with owner |
| `sdk/messaging/embedded/publish.go` | Implementation helpers `agent.Send`, `agent.Publish`, `agent.publish` plus 3 more. | Private, keep with owner |
| `sdk/messaging/messagingtest/channels.go` | Implementation helpers `existingChannel`, `joinExistingDoesNotRecreateDeletedChannel`, `channelAuthorization` plus 16 more. | Private, keep with owner |
| `sdk/messaging/messagingtest/contract.go` | Defines `Backend`, `Factory`, `Run`. | Shared package |
| `sdk/messaging/messagingtest/inboxes.go` | Implementation helpers `directInboxContract`, `directInboxQuotaContract`, `directInboxReservationContract` plus 4 more. | Private, keep with owner |
| `sdk/messaging/tools/schema_contract_test.go` | Cases `TestToolSchemaContracts`. | Test with owner |
| `sdk/messaging/tools/tools.go` | Defines `SendDMName`, `SendDMDescription`, `SendDM` plus 60 more. | Public package |
| `sdk/messaging/tools/tools_test.go` | Cases `TestSelectedToolsBindSharedRecipeToActualCaller`, `TestBrokerBindingExposesNoToolsByItself`, `TestMessagingSchemasRejectExtraCapabilities` plus 5 more. | Test with owner |
| `sdk/messaging/tools/zz_tools_gen.go` | Generated declarations `CreateChannel.Definition`, `CreateChannel.Execute`, `DeleteChannel.Definition` plus 13 more. | Generated with owner |
| `sdk/messaging/tools/testdata/tool_schemas.json` | JSON schema snapshot for tool contract tests. | Keep with owner |
| `sdk/model/capabilities.go` | Defines `InputContextWindow`, `ContextResetter`, `RuntimeContextPromoter` plus 11 more. | Public package |
| `sdk/model/catalog.go` | Defines `ErrModelNotFound`, `ModelCatalog`, `ModelInfo` plus 1 more. | Public package |
| `sdk/model/catalog_test.go` | Cases `TestUsableInputTokens`. | Test with owner |
| `sdk/model/client.go` | Defines `Config`, `Client`, `ClientSet` plus 6 more. | Public package |
| `sdk/model/client_test.go` | Cases `TestClientSetOwnsNamesAndMaps`, `TestSelectionPreservesOptionalResetCapability`. | Test with owner |
| `sdk/model/content.go` | Defines `ContentPart`, `ContentPart.MarshalJSON`, `ContentPart.UnmarshalJSON` plus 1 more. | Public package |
| `sdk/model/content_test.go` | Cases `TestToolContentProjectionAndOwnership`, `TestToolContentAbsentAndExplicitEmpty`, `TestBackgroundResultRetentionIsDurable`. | Test with owner |
| `sdk/model/image.go` | Defines `MaxImageBytes`, `ImageFormats`, `Image` plus 10 more. | Public package |
| `sdk/model/image_test.go` | Cases `TestImageOwnershipAndMessageRoundTrip`, `BenchmarkImageSnapshots`, `TestImageRejectsAnimationAndTruncation` plus 1 more. | Test with owner |
| `sdk/model/immutable.go` | Defines `List`, `NewList`, `List.Len` plus 15 more. | Public package |
| `sdk/model/mcp.go` | Defines `ToolDiscoveryMode`, `ToolDiscoveryClient`, `ToolDiscoveryHybrid`, `ToolDiscoveryProvider` plus 6 more. | Public package |
| `sdk/model/mcp_test.go` | Cases `TestProviderMCPRequestSnapshotsAndOmitsResolver`. | Test with owner |
| `sdk/model/message.go` | Defines `Replay`, `NewReplay`, `Replay.Provider` plus 25 more. | Public package |
| `sdk/model/model.go` | Defines `Model`, `Role`, `Developer` plus 16 more. | Public package |
| `sdk/model/model_test.go` | Cases `TestUsageAggregationAndSnapshots`, `TestImmutableMessageConstructionAndInputs`, `TestImmutableRequestsAndSchemaInputs` plus 7 more. | Test with owner |
| `sdk/model/prepared_request.go` | Defines `PreparedRequest`, `PrepareRequest`, `PreparedRequest.ToolPrefixRestart` plus 5 more. | Public package |
| `sdk/model/prepared_request_test.go` | Cases `TestPreparedRequestCacheAndIsolation`, `TestPreparedRequestSharedCountAndWaitCancellation`, `TestPreparedRequestUnsupported` plus 5 more. | Test with owner |
| `sdk/model/prepared_text.go` | Defines `PreparedText`, `NewPreparedText`, `PreparedText.String` plus 5 more. | Public package |
| `sdk/model/prepared_text_test.go` | Cases `TestPreparedTextExactRawAndSharedJSON`, `TestMessagePreparedTextSurvivesMetadataCopies`, `TestPreparedToolResultPreservesDataAndEnvelope` plus 2 more. | Test with owner |
| `sdk/model/request.go` | Defines `RequestInput`, `Request`, `NewRequest` plus 15 more. | Public package |
| `sdk/model/tool_loading.go` | Defines `ToolLoadingCapabilities`, `ClientSearchToolName`, `ToolSessionBinding` plus 9 more. | Public package |
| `sdk/model/tools.go` | Defines `ToolDefinitionInput`, `ToolDefinition`, `NewToolDefinition` plus 44 more. | Public package |
| `sdk/provider/README.md` | Provider prompt caching defaults, verification, and research. | Keep with owner |
| `sdk/provider/connection.go` | Defines `AuthenticateFunc`, `ConnectionConfig`, `EnvironmentConnection` plus 7 more. | Public package |
| `sdk/provider/connection_test.go` | Cases `TestConnectionValidation`, `TestConnectionSnapshot`, `TestCustomAuthenticationConfiguration`. | Test with owner |
| `sdk/provider/anthropic/anthropic.go` | Defines `ModelConfig`, `Model`, `Client.SelectModel` plus 23 more. | Public package |
| `sdk/provider/anthropic/catalog.go` | Defines `Client.ListModels`, `Client.ModelInfo`. | Public package |
| `sdk/provider/anthropic/http_test.go` | Cases `TestNativeArgumentsRemainIndependentOfPublicProjection`, `TestManualThinkingBudgetMustFitOutputLimit`, `TestOptionalUsageAndDiagnosticValues` plus 8 more. | Test with owner |
| `sdk/provider/anthropic/mcp.go` | Implementation helpers `mcpBeta`, `mcpServer`, `mcpToolConfig` plus 3 more. | Private, keep with owner |
| `sdk/provider/anthropic/mcp_test.go` | Cases `TestProviderMCPAllowlistAndPauseReplay`. | Test with owner |
| `sdk/provider/anthropic/reset_test.go` | Cases `TestResetRejectsManualToolContinuationAndEmptyAssistant`. | Test with owner |
| `sdk/provider/google/catalog.go` | Defines `Client.ListModels`, `Client.ModelInfo`. | Public package |
| `sdk/provider/google/direct_test.go` | Cases `TestNativeReplayOwnsPreciseArguments`, `TestOptionalUsageCountersAndAuthoritativeTotal`, `TestThoughtTokensIncludedOnlyInFallbackTotal` plus 3 more. | Test with owner |
| `sdk/provider/google/google.go` | Defines `ModelConfig`, `Model`, `Client.SelectModel` plus 20 more. | Public package |
| `sdk/provider/google/mcp.go` | Implementation helpers `Model.validateProviderMCP`, `Model.validateMCPServer`, `Model.addProviderMCP`. | Private, keep with owner |
| `sdk/provider/google/mcp_test.go` | Cases `TestProviderMCPRequestAndReplay`, `TestProviderMCPFailsClosedBeforeDispatch`. | Test with owner |
| `sdk/provider/google/tool_loading_test.go` | Cases `TestGoogleClientRetrievalReturnsTypedSchemas`, `TestGoogleToolReplacementRestartsCompletedPrefix`, `TestGooglePrefixRestartKeepsToolResultImage` plus 1 more. | Test with owner |
| `sdk/provider/inception/catalog.go` | Defines `Client.ListModels`, `Client.ModelInfo`. | Public package |
| `sdk/provider/inception/inception.go` | Defines `ModelConfig`, `Model`, `Client.SelectModel` plus 19 more. | Public package |
| `sdk/provider/inception/inception_test.go` | Cases `TestInceptionToolRoundTripAndFrozenOptions`, `TestInceptionFinishReasonsAndUnsupportedMessages`, `TestInceptionUsageDetails` plus 4 more. | Test with owner |
| `sdk/provider/internal/chatcompletions/options.go` | Defines `FreezeOptions`, `MarshalToolChoice`. | Internal |
| `sdk/provider/internal/chatcompletions/request.go` | Defines `Request`. | Internal |
| `sdk/provider/internal/chatcompletions/response.go` | Defines `Assistant`, `Choice`, `SingleChoice` plus 4 more. | Internal |
| `sdk/provider/internal/chatcompletions/usage.go` | Implementation helpers `readUsage`, `usageDetail`. | Internal |
| `sdk/provider/internal/conformance/catalog_test.go` | Cases `TestLiveModelCatalogs`, `TestModelCatalogRejectsRepeatedPageToken`, `TestTypeSafeModelCatalog` plus 1 more. | Internal test |
| `sdk/provider/internal/conformance/client_auth_test.go` | Cases `TestClientConstructionDoesNotAuthenticate`, `TestAuthenticationCancellationDoesNotReachProvider`, `TestConfiguredModelID`. | Internal test |
| `sdk/provider/internal/conformance/content_test.go` | Cases `TestAdaptersProjectToolContentWithoutStructuredSecrets`, `TestAdapterInputContextWindows`, `TestPortableHistoryAcrossAdapters` plus 9 more. | Internal test |
| `sdk/provider/internal/conformance/proxy_test.go` | Cases `TestNativeProxyAdapters`. | Internal test |
| `sdk/provider/internal/conformance/restart_image_test.go` | Cases `TestPrefixRestartKeepsNativeToolResultImage`. | Internal test |
| `sdk/provider/internal/conformance/tool_loading_test.go` | Cases `TestNativeHostedToolLoading`, `TestInlineToolUpdatesUseSameGenerationAndCountingInput`. | Internal test |
| `sdk/provider/internal/conversation/history.go` | Defines `PortableHistory`, `CallID`, `ResultID` plus 1 more. | Internal |
| `sdk/provider/internal/conversation/history_test.go` | Cases `TestPortableHistoryPairsAndOwnership`, `TestNativeCorrelationIsPerExchange`, `TestNativeBatchCorrelatesReorderedResultsByPublicID` plus 2 more. | Internal test |
| `sdk/provider/internal/conversation/images.go` | Defines `HasImages`, `PartEncoder`, `PartEncoder.Parts` plus 2 more. | Internal |
| `sdk/provider/internal/conversation/limits.go` | Defines `ValidateModelConfig`, `InputWindow`, `NewInputWindow` plus 2 more. | Internal |
| `sdk/provider/internal/conversation/limits_test.go` | Cases `TestValidateModelConfig`. | Internal test |
| `sdk/provider/internal/conversation/tool_context.go` | Defines `ProjectToolPrefix`. | Internal |
| `sdk/provider/internal/conversation/tool_parameters.go` | Defines `ToolParameters`. | Internal |
| `sdk/provider/internal/conversation/tool_parameters_test.go` | Cases `TestToolParametersStrictScheduling`. | Internal test |
| `sdk/provider/internal/providertest/providertest.go` | Defines `Connection`, `RoundTripper`, `RoundTripper.RoundTrip` plus 7 more. | Internal |
| `sdk/provider/internal/wire/auth_test.go` | Cases `TestAuthenticationFailurePreservesIdentityWithoutRequest`, `TestAuthenticationCallbacksAreConcurrentAndReceiveFinalHeaders`, `TestAuthenticationCanRestoreBodyForSigning` plus 3 more. | Internal test |
| `sdk/provider/internal/wire/encode.go` | Defines `Body`, `Body.Len`, `Body.Reader` plus 1 more. | Internal |
| `sdk/provider/internal/wire/encode_test.go` | Cases `TestEncodeImmutableJSONAndFallback`, `TestEncodeInvalidImmutableJSONStopsHTTP`, `TestEncodeImmutableScalars` plus 10 more. | Internal test |
| `sdk/provider/internal/wire/endpoint.go` | Defines `ClientBaseURL`. | Internal |
| `sdk/provider/internal/wire/endpoint_test.go` | Cases `TestClientBaseURL`. | Internal test |
| `sdk/provider/internal/wire/http.go` | Defines `HTTP`, `HTTP.Post`, `HTTP.Get` plus 1 more. | Internal |
| `sdk/provider/internal/wire/http_test.go` | Cases `TestHTTPResponseSizeLimit`, `TestHTTPRejectsOversizedChunkedResponse`, `TestHTTPReadErrorsCloseResponse`. | Internal test |
| `sdk/provider/internal/wire/options.go` | Defines `Object`, `Merge`, `Options` plus 1 more. | Internal |
| `sdk/provider/internal/wire/options_test.go` | Cases `TestExtensionMerge`. | Internal test |
| `sdk/provider/internal/wire/response.go` | Defines `ResponseBlock`, `ResponseBlock.UnmarshalJSON`, `DecodeObject` plus 3 more. | Internal |
| `sdk/provider/internal/wire/response_test.go` | Cases `TestResponseBlockOwnsInput`, `TestMetadata`. | Internal test |
| `sdk/provider/openai/catalog.go` | Defines `Client.ListModels`, `Client.ModelInfo`. | Public package |
| `sdk/provider/openai/catalog_limits.go` | Implementation helpers `publishedModelLimits`. | Private, keep with owner |
| `sdk/provider/openai/catalog_test.go` | Cases `TestOpenAIModelCatalog`, `TestOpenAIModelCatalogRemoteLookup`. | Test with owner |
| `sdk/provider/openai/decisions.go` | Defines `DecisionModelConfig`, `DecisionOptions`, `DecisionCacheOptions` plus 24 more. | Public package |
| `sdk/provider/openai/decisions_test.go` | Cases `TestDecisionNativeRoundTrip`, `TestDecisionErrors`, `TestDecisionValidation` plus 1 more. | Test with owner |
| `sdk/provider/openai/mcp.go` | Implementation helpers `mcpLabel`, `Model.validateProviderMCP`, `hasProviderMCP` plus 5 more. | Private, keep with owner |
| `sdk/provider/openai/mcp_test.go` | Cases `TestResponsesMCPWireAndReplay`, `TestResponsesProviderMCPCredentialFailuresAreRedacted`, `TestResponsesProviderDiscoveryRequiresSupportedDirectModel`. | Test with owner |
| `sdk/provider/openai/openai.go` | Defines `ModelConfig`, `Model`, `Client.SelectModel` plus 25 more. | Public package |
| `sdk/provider/openai/openai_test.go` | Cases `TestRuntimeContextWireAndPromotion`, `TestOpenAIEmptyRequestWireShapes`, `TestOpenAICountingOptionsStayFrozenAndScoped` plus 18 more. | Test with owner |
| `sdk/provider/openai/tool_loading_test.go` | Cases `TestResponsesReplacesExistingInlineSchemaAtItsTurn`, `TestResponsesInlineUpdatesKeepDeferredSearchLocal`, `TestResponsesRemovalRejectsImpossibleToolChoiceBeforeDispatch`. | Test with owner |
| `sdk/provider/openrouter/catalog.go` | Defines `Client.ListModels`, `Client.ModelInfo`. | Public package |
| `sdk/provider/openrouter/openrouter.go` | Defines `ErrIncompatibleReplay`, `ModelConfig`, `Model` plus 22 more. | Public package |
| `sdk/provider/openrouter/openrouter_test.go` | Cases `TestToolReplayAndFrozenOptions`, `TestSelectionValidationAndNoIO`, `TestMalformedRepliesAndEmbeddedErrors` plus 4 more. | Test with owner |
| `sdk/provider/typesafe/catalog.go` | Defines `Client.ListModels`, `Client.ModelInfo`. | Public package |
| `sdk/provider/typesafe/decision_test.go` | Cases `TestDecisionNativeContract`, `TestDecisionErrorsAndCancellation`, `TestDecisionConcurrentCalls` plus 6 more. | Test with owner |
| `sdk/provider/typesafe/typesafe.go` | Defines `ClientConfig`, `Client`, `NewClient` plus 17 more. | Public package |
| `sdk/resource/resource.go` | Public read-only namespace mounts, filesystem views, and listing. | Public package |
| `sdk/resource/resource_test.go` | Cases `TestMembershipIsSnapshottedButContentsAreLive`, `TestMountMergesDirectoriesAndRejectsConflicts`, `TestReadRejectsInvalidEncodingBoundsAndCancellation` plus 5 more. | Test with owner |
| `sdk/skill/dispatcher.go` | Defines `Dispatcher`, `RunSkillScriptName`, `Dispatcher.Definition` plus 4 more. | Public package |
| `sdk/skill/load.go` | Defines `LoadSkillName`, `LoadSkillDescription`, `LoadSkill` plus 4 more. | Public package |
| `sdk/skill/skill.go` | Defines `DefaultMaxSkillBytes`, `Definition`, `Catalog` plus 3 more. | Public package |
| `sdk/skill/skill_test.go` | Cases `TestLoadSkillBoundsAndEncoding`, `TestLoadRechecksSkillPath`, `TestCatalogMetadataAndLazyFiles` plus 8 more. | Test with owner |
| `sdk/skill/sources.go` | Defines `Definition.SourceDirectory`, `Mount`, `Discover` plus 3 more. | Public package |
| `sdk/skill/zz_tools_gen.go` | Generated declarations `LoadSkill.Definition`, `LoadSkill.Execute`. | Generated with owner |
| `sdk/skill/testdata/tool_schemas.json` | JSON schema snapshot for tool contract tests. | Keep with owner |
| `sdk/tool/execution.go` | Defines `Implementation`, `Rebind`, `ExecutionMode` plus 11 more. | Public package |
| `sdk/tool/execution_test.go` | Cases `TestExecutionModesAndArguments`, `TestModelChosenBackgroundLifetime`, `TestExecutionSchemaOwnershipAndRejection` plus 15 more. | Test with owner |
| `sdk/tool/registry.go` | Tool registration, lookup, schema freezing, and execution validation. | Public package |
| `sdk/tool/schema.go` | Tool argument decoding and schema derivation and validation. | Public package |
| `sdk/tool/schema_internal_test.go` | Cases `TestDerivedSchemaRejectsDuplicateJSONFields`. | Test with owner |
| `sdk/tool/schema_test.go` | Cases `TestDerivedSchemaBoundaries`, `TestTypedIntegerRangeIsAdvertisedAndEnforced`. | Test with owner |
| `sdk/tool/tool.go` | Public tool interface, invocation and description contexts, definitions, and results. | Public package |
| `sdk/tool/tool_test.go` | Cases `TestRegistryLookup`, `TestArgumentValidation`, `TestRegistryNestedSchemaOwnershipAndNumbers` plus 10 more. | Test with owner |
| `sdk/tool/background/background.go` | Defines `BackgroundTools`, `WaitToolName`, `WaitToolDescription` plus 24 more. | Public package |
| `sdk/tool/background/background_test.go` | Cases `TestBackgroundToolsBundleAndPolicy`, `TestBackgroundControls`. | Test with owner |
| `sdk/tool/background/schema_contract_test.go` | Cases `TestToolSchemaContracts`. | Test with owner |
| `sdk/tool/background/zz_tools_gen.go` | Generated declarations `CancelBackground.Definition`, `CancelBackground.Execute`, `ListBackground.Definition` plus 5 more. | Generated with owner |
| `sdk/tool/background/testdata/tool_schemas.json` | JSON schema snapshot for tool contract tests. | Keep with owner |
| `sdk/tool/files/LICENSE.opencode` | License for the incorporated OpenCode material. | Keep with owner |
| `sdk/tool/files/README.md` | File-tool notes and production position pagination. | Keep with owner |
| `sdk/tool/files/edit.go` | Defines `EditFileName`, `EditFileDescription`, `EditFile` plus 4 more. | Public package |
| `sdk/tool/files/edit_test.go` | Cases `TestEditFile`, `TestEditGrowthBounds`, `TestEditPatchValidation` plus 2 more. | Test with owner |
| `sdk/tool/files/edit_unix_test.go` | Cases `TestEditRejectsFIFO`. Build constraint `unix`. | Test with owner |
| `sdk/tool/files/files.go` | Package setup. | Public |
| `sdk/tool/files/files_test.go` | Cases `TestFileTools`, `TestReadFileBoundsAndEncoding`, `TestReadNumberedRanges` plus 3 more. | Test with owner |
| `sdk/tool/files/glob.go` | Defines `GlobName`, `GlobDescription`, `Glob` plus 3 more. | Public package |
| `sdk/tool/files/pagination.go` | Implementation helpers `resourceVersion`, `paginationVersion`, `maxPageCursorBytes` plus 6 more. | Private, keep with owner |
| `sdk/tool/files/pagination_test.go` | Cases `TestReadCursorPreservesRawPositionAndExplicitRange`, `TestReadCursorDefaultPageAndSelectedUTF8`, `TestReadCursorOverflowResumesAtBeginningOfLine` plus 11 more. | Test with owner |
| `sdk/tool/files/read.go` | Defines `ReadFileName`, `ReadFileDescription`, `ReadFile` plus 3 more. | Public package |
| `sdk/tool/files/read_identity_other.go` | Implementation helpers `readFileIdentity`. Build constraint `!unix`. | Private, keep with owner |
| `sdk/tool/files/read_identity_unix.go` | Implementation helpers `readFileIdentity`. Build constraint `unix`. | Private, keep with owner |
| `sdk/tool/files/resources_test.go` | Cases `TestNamespaceReadRootsAndSingleFileSearch`, `TestNamespaceSearchAndGlobPaginationPreserveDirectoryOrder`, `TestNamespaceReadPaginatesNonseekableFilesAndRejectsReloadCursor` plus 1 more. | Test with owner |
| `sdk/tool/files/schema_contract_test.go` | Cases `TestToolSchemaContracts`. | Test with owner |
| `sdk/tool/files/search.go` | Defines `SearchName`, `SearchDescription`, `Search` plus 5 more. | Public package |
| `sdk/tool/files/search_modes_test.go` | Cases `TestSearchModes`, `TestSearchModesValidateWholeFileBeforeResults`, `TestSearchAndReadHostPaths` plus 2 more. | Test with owner |
| `sdk/tool/files/search_test.go` | Cases `TestGlobPatternsAndScope`, `TestSearchStructuredMatches`, `TestSearchLimitsAndValidation` plus 11 more. | Test with owner |
| `sdk/tool/files/view_image.go` | Defines `ViewImage`, `ViewImage.Definition`, `ViewImage.Execute`. | Public package |
| `sdk/tool/files/walk.go` | Implementation helpers `walkHostSearchAfter`, `walkResourceOrHost`, `compareSearchPaths` plus 1 more. | Private, keep with owner |
| `sdk/tool/files/write.go` | Defines `WriteFileName`, `WriteFileDescription`, `WriteFile` plus 3 more. | Public package |
| `sdk/tool/files/zz_tools_gen.go` | Generated declarations `EditFile.Definition`, `EditFile.Execute`, `Glob.Definition` plus 7 more. | Generated with owner |
| `sdk/tool/files/testdata/tool_schemas.json` | JSON schema snapshot for tool contract tests. | Keep with owner |
| `sdk/tool/sandbox/Dockerfile` | Builds the standalone sandbox runner image. | Keep with owner |
| `sdk/tool/sandbox/Dockerfile.dockerignore` | Build-context rules for the standalone sandbox image. | Keep with owner |
| `sdk/tool/sandbox/README.md` | Command sandbox use and evaluated backends. | Keep with owner |
| `sdk/tool/sandbox/backend_test.go` | Cases `TestBackendStructuredProtocol`, `TestBackendStartupFailureAndCancellation`, `TestBackendCancellationUnblocksInitialWrite` plus 11 more. | Test with owner |
| `sdk/tool/sandbox/sandbox.go` | Defines `Config`, `Executor`, `New` plus 5 more. | Public package |
| `sdk/tool/sandbox/sandbox_test.go` | Cases `TestRunnerRejectsOtherProtocolVersions`, `TestPythonStructuredCallsAndPartialFailure`, `TestPythonParallelCallsCorrelateOutOfOrder` plus 9 more. | Test with owner |
| `sdk/tool/sandbox/zz_tools_gen.go` | Generated declarations `_`, `codeTool.Definition`, `codeTool.Execute` plus 3 more. | Generated with owner |
| `sdk/tool/sandbox/cmd/zenloop-sandbox/main.go` | Executable entry point and command wiring. | Command |
| `sdk/tool/sandbox/docker/docker.go` | Defines `Config`, `Backend`, `New` plus 1 more. | Public package |
| `sdk/tool/sandbox/docker/docker_integration_test.go` | Cases `TestDockerIsolation`. | Test with owner |
| `sdk/tool/sandbox/docker/docker_test.go` | Cases `TestDockerHelper`, `TestDockerLifecycleAndFixedPolicy`, `TestDockerCancellationDuringCreateRemovesContainer` plus 2 more. | Test with owner |
| `sdk/tool/sandbox/internal/runner/runner.go` | Defines `Run`. | Internal |
| `sdk/tool/sandbox/internal/runner/zenloop_tools.py` | Python helper embedded by the sandbox runner for tool calls. | Internal asset |
| `sdk/tool/sandbox/internal/wire/catalog_test.go` | Cases `TestCatalogRoundtripPreservesImmutableDefinitions`. | Internal test |
| `sdk/tool/sandbox/internal/wire/wire.go` | Defines `ProtocolVersion`, `MaxFrame`, `MaxPayload` plus 18 more. | Internal |
| `sdk/tool/shell/capture_test.go` | Cases `TestCapturePrefix`, `BenchmarkShellCapture`. | Test with owner |
| `sdk/tool/shell/process_other.go` | Implementation helpers `prepareProcess`, `stopProcessGroup`. Build constraint `!darwin && !linux`. | Private, keep with owner |
| `sdk/tool/shell/process_unix.go` | Implementation helpers `prepareProcess`, `stopProcessGroup`. Build constraint `darwin \|\| linux`. | Private, keep with owner |
| `sdk/tool/shell/schema_contract_test.go` | Cases `TestToolSchemaContracts`. | Test with owner |
| `sdk/tool/shell/shell.go` | Defines `DefaultMaxOutputBytes`, `ShellName`, `ShellDescription` plus 4 more. | Public package |
| `sdk/tool/shell/shell_test.go` | Cases `TestShellOutputAndFailure`, `TestBashSyntaxAndMissingExecutable`, `TestShellInheritsProcessEnvironment`. | Test with owner |
| `sdk/tool/shell/shell_unix_test.go` | Cases `TestShellCancellationKillsDescendants`. Build constraint `darwin \|\| linux`. | Test with owner |
| `sdk/tool/shell/zz_tools_gen.go` | Generated declarations `Shell.Definition`, `Shell.Execute`. | Generated with owner |
| `sdk/tool/shell/testdata/tool_schemas.json` | JSON schema snapshot for tool contract tests. | Keep with owner |
| `sdk/tool/tooltest/tooltest.go` | Defines `Fixture`, `Fixture.Definition`, `Fixture.Execute` plus 5 more. | Shared package |
| `sdk/toolworker/boundary_test.go` | Cases `TestRemotePlacementAndContext`, `TestPartialResultsAndHostMetadata`, `TestBuiltinToolsHaveDirectAndRemoteParity` plus 2 more. | Test with owner |
| `sdk/toolworker/client.go` | Defines `Client`, `Dial`, `Client.Tools` plus 2 more. | Public package |
| `sdk/toolworker/config.go` | Defines `ClientConfig`, `ServerConfig`. | Public package |
| `sdk/toolworker/errors.go` | Defines `ToolError`, `ToolError.Error`, `InvocationError` plus 2 more. | Public package |
| `sdk/toolworker/execution_test.go` | Cases `TestRawValidationGrantsAndDuplicateIDs`, `TestConcurrencyCancellationAndCloseOwnership`, `TestDefaultLimits` plus 3 more. | Test with owner |
| `sdk/toolworker/filescope.go` | Defines `FileScope`. | Public package |
| `sdk/toolworker/fixture_test.go` | Test fixtures or helpers `testTool`, `testTool.Definition`, `testTool.Execute` plus 13 more. | Test with owner |
| `sdk/toolworker/generate-worker-protocol.sh` | Regenerates or checks the private worker protocol bindings. | Keep with owner |
| `sdk/toolworker/limits.go` | Defines `Limits`. | Public package |
| `sdk/toolworker/payload_test.go` | Cases `TestHostRejectsAdversarialOutput`, `TestPayloadBoundariesAndDeadline`, `TestEmptyAndNonUTF8ToolErrors` plus 3 more. | Test with owner |
| `sdk/toolworker/protocol.go` | Defines `ExecutionRunning`, `ExecutionSucceeded`, `ExecutionFailed` plus 2 more. | Public package |
| `sdk/toolworker/recovery_test.go` | Cases `TestUncertainMutationIsNotReplayed`, `TestWorkerRestartDoesNotRecreateSession`, `TestTransportDisconnectAfterMutation`. | Test with owner |
| `sdk/toolworker/server.go` | Defines `Server`, `NewServer`, `Server.Serve`. | Public package |
| `sdk/toolworker/session_test.go` | Cases `TestAuthentication`, `TestContractsAndSessionLifecycle`, `TestOpenSessionRequiresV1` plus 4 more. | Test with owner |
| `sdk/toolworker/internal/wire/worker.pb.go` | Generated declarations `Contract`, `Contract.Reset`, `Contract.String` plus 67 more. | Generated with owner |
| `sdk/toolworker/internal/wire/worker.proto` | Private tool worker RPC and message definitions. | Internal asset |
| `sdk/toolworker/internal/wire/worker_grpc.pb.go` | Generated declarations `ToolWorker_OpenSession_FullMethodName`, `ToolWorker_Execute_FullMethodName`, `ToolWorker_GetExecution_FullMethodName` plus 12 more. | Generated with owner |
| `sdk/tracing/content.go` | Defines `ContentConfig`, `Content`, `ContentModelInput` plus 7 more. | Public package |
| `sdk/tracing/names.go` | Defines `KindSession`, `KindTask`, `KindModel` plus 51 more. | Public package |
| `sdk/tracing/names_test.go` | Cases `TestCompletedEventMatchesEveryNativeSpanKind`, `TestIsStartEventSelectsOnlyNativeStarts`, `TestOutcomeClassifiesErrors`. | Test with owner |
| `sdk/tracing/provider.go` | Defines `Config`, `Provider`, `NewProvider` plus 3 more. | Public package |
| `sdk/tracing/span.go` | Defines `Trace`, `Provider.StartTrace`, `Trace.End` plus 6 more. | Public package |
| `sdk/tracing/traceparent.go` | Defines `Traceparent`, `ExtractTraceparent`. | Public package |
| `sdk/tracing/tracing.go` | Defines `SpanContext`, `Operation`, `Result` plus 13 more. | Public package |
| `sdk/tracing/tracing_test.go` | Cases `TestContentCaptureDisabledByDefault`, `TestContentFilterRunsBeforeTruncation`, `TestContentFilterRejectionAndPanicDiscardContent` plus 12 more. | Test with owner |
| `sdk/tracing/jsontrace/jsontrace.go` | Defines `Processor`, `Option`, `WithStarts` plus 8 more. | Public package |
| `sdk/tracing/jsontrace/jsontrace_test.go` | Cases `TestJSONPreservesMetadataAndWholeConcurrentRecords`, `TestWriteErrorsSurviveFlushAndShutdown`, `TestFlushContextBoundsWaitingForBlockedWrite` plus 2 more. | Test with owner |
| `sdk/tracing/oteladapter/oteladapter.go` | Defines `Config`, `Processor`, `NewEnvironmentProcessor` plus 8 more. | Public package |
| `sdk/tracing/oteladapter/oteladapter_test.go` | Cases `TestHTTPExportPreservesNativeIdentityContextAndMeasurements`, `TestDroppedOTelSpanPropagatesUnsampledNativeContext`, `TestApplicationOTelChildUsesDistinctIDUnderNativeSpan` plus 3 more. | Test with owner |
| `sdk/wordid/example_test.go` | Cases `ExampleGenerator`. | Test with owner |
| `sdk/wordid/wordid.go` | Readable IDs, generator counters, local and reservation-backed allocation, and prefixing. | Public package |
| `sdk/wordid/wordid_test.go` | Cases `TestNextFormat`, `TestRepeatedTriples`, `TestIndependentGenerators` plus 10 more. | Test with owner |
| `sdk/work/work.go` | Defines `Lifetime`, `SessionLifetime`, `TaskLifetime` plus 13 more. | Public package |
| `sdk/work/work_test.go` | Cases `TestLifetimeValidAcceptsOnlyDeclaredLifetimes`. | Test with owner |
| `sdk/workflow/definition.go` | Defines `ValidName`, `Team`, `TeamRole` plus 16 more. | Public package |
| `sdk/workflow/definition_test.go` | Cases `TestValidateStepsPassesReferenceRequirements`, `TestValidateTeam`, `TestValidName`. | Test with owner |
| `sdk/workflow/runner.go` | Defines `Status`, `Running`, `Succeeded` plus 13 more. | Public package |
| `sdk/workflow/runner_test.go` | Cases `TestRunResolvesDefinitionsAndReportsAdmissionOrder`, `TestRunRejectsInvalidPrograms`, `TestRecordingFailureJoinsRunningAssignment` plus 3 more. | Test with owner |
| `sdk/workspace/aliases_other.go` | Implementation helpers `hasAliases`. Build constraint `!unix`. | Private, keep with owner |
| `sdk/workspace/aliases_unix.go` | Implementation helpers `hasAliases`. Build constraint `unix`. | Private, keep with owner |
| `sdk/workspace/open_other.go` | Implementation helpers `open`, `openRoot`. Build constraint `!unix`. | Private, keep with owner |
| `sdk/workspace/open_unix.go` | Implementation helpers `open`, `openRoot`. Build constraint `unix`. | Private, keep with owner |
| `sdk/workspace/scope.go` | Defines `Rule`, `Scope`, `FS.Scoped` plus 3 more. | Public package |
| `sdk/workspace/scope_test.go` | Cases `TestScopedWorkspaceExcludesManagedSourcesAndAliases`. | Test with owner |
| `sdk/workspace/update_test.go` | Cases `TestUpdateTextValidationAndConcurrentUpdates`, `TestUpdateTextCoordinatesWriteText`. | Test with owner |
| `sdk/workspace/workspace.go` | Defines `DefaultMaxReadBytes`, `FS`, `Open` plus 11 more. | Public package |
| `sdk/workspace/workspace_test.go` | Cases `TestWorkspaceFileOperations`, `TestWorkspaceOutsidePaths`, `TestWorkspaceDefaultDirectory` plus 5 more. | Test with owner |

</details>
