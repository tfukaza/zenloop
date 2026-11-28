import { Show, For } from "solid-js";
export function Message(props: { value: unknown }) {
  const outer = props.value as Record<string, unknown>,
    m = (outer.message || outer) as {
      role?: string;
      text?: string;
      reasoning?: string[];
      tool_calls?: unknown[];
      tool_results?: unknown[];
    };
  return (
    <>
      <small>{m.role || "message"}</small>
      <Show when={m.reasoning?.length}>
        <details>
          <summary>Reasoning summary</summary>
          <pre>{m.reasoning?.join("\n\n")}</pre>
        </details>
      </Show>
      <Show when={m.text}>
        <pre>{m.text}</pre>
      </Show>
      <For each={m.tool_calls || []}>
        {(call) => (
          <details>
            <summary>
              Tool call · {String((call as { name?: string }).name || "tool")}
            </summary>
            <pre>{JSON.stringify(call, null, 2)}</pre>
          </details>
        )}
      </For>
      <For each={m.tool_results || []}>
        {(result) => (
          <details>
            <summary>Tool result</summary>
            <pre>{JSON.stringify(result, null, 2)}</pre>
          </details>
        )}
      </For>
    </>
  );
}
