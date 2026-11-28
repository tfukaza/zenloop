# Image input

Default-off image attachments, tool results, provider delivery, and bounded transports.

Image input is optional and disabled by default. Set `Images: true` in an agent's
`agentctx.AgentParameters`, or `images: true` in Code agent configuration. Updates
apply between turns. Parent settings do not implicitly enable child agents.
The host declares that its selected model accepts images; Zenloop does not infer
vision support from model names. OpenAI Responses, Anthropic Messages, Google
Interactions, and OpenRouter Chat Completions serialize image input. Inception
remains text-only.

## Messages and results

Construct validated immutable images with `model.NewImage(mimeType, encodedBytes)`.
Use ordered `model.ContentPart` values containing either `Text` or `Image` in
`sdk.UserMessage`, then call `Session.StartInput` or submit `Operation.Input`.
String-based APIs remain available. Tools return the same parts in
`tool.Result.Content`; business JSON remains in `Data`. Nil content preserves the
existing JSON envelope; an explicitly empty slice suppresses it.

Images retain their original bytes. Static PNG, JPEG, WebP, and single-frame GIF
are recognized; destination adapters may support a smaller set. Images disabled
for a destination are replaced by textual omission notices in requests. Retained
history and durable transcripts keep the images, allowing later configuration
changes to deliver them. Ordinary text previews and traces exclude binary data.

`view_image` reads a local file, `skills://` resource, or `docs://` resource. Code
selects it by default when images are enabled, subject to explicit tool selection
and permission rules. It does not fetch URLs, crop, resize, or recompress images.
MCP tools and resource readers convert inline image data into the same parts;
resource links are not automatically fetched.

## Code execution and transport limits

Python code uses `tools.call_result` to inspect a tool's full data and content.
Call `tools.emit_image(part)` to forward a selected image part to the model.
Intermediate images are not automatically displayed. Stdout and stderr remain
bounded independently.

Sandbox `Config.MaxPayloadBytes`, toolworker `ClientConfig.MaxPayloadBytes`, and
worker `Limits.MaxPayloadBytes` accept larger serialized payloads. Zero retains
the 1 MiB default. Limits include business JSON and serialized content, including
base64 expansion. Frame bounds grow with configured payload limits. Worker
sessions negotiate the lower client/server cap. Operation queues retain their
4 MiB default; increase their byte budget explicitly for larger attachments.

Worker protocol version 3 negotiates payload caps using the authenticated
`zenloop-max-payload` gRPC metadata header. Upgrade worker and client binaries
together. Sandbox runners must come from the matching Zenloop revision; protocol
3 carries the configured limit in the initial bounded start frame.

Compaction has its own default-off `Images` option (`compaction.images` in YAML).
Enable it only when the selected summary model accepts images. Text summarization
uses visible content and image notices. When enabled, chronological image requests
then fold visual facts into that checkpoint, with source-message provenance. Each
older image is sent once; recent retained images are excluded. Each image request
counts against summary call and input-window limits. Failed compaction leaves
history unchanged. Without this option, summary inputs contain omission notices.
Image input does not enable image generation, audio/video, or PDF rendering.

## Validation limits and example

The image constructor admits at most 20 MiB of original encoded bytes and
100 million pixels, and validates the complete static image. Per-adapter and
transport limits may be smaller. There are no automatic uploads or transformations.

Run `go run ./sdk/examples/images` for a credential-free demonstration of retaining
an attachment while images are off, then delivering it after an explicit update.

The immutable snapshot benchmark (`go test ./sdk/model -run '^$' -bench BenchmarkImageSnapshots -benchmem`) exercises `Message.Input` and `Message.Content` with an image. An Apple M4 sample retained the shared payload and allocated 128 bytes in two allocations per iteration; this is a workload observation rather than a guaranteed budget.
