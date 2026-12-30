import { render } from "solid-js/web";
import { createSignal, For, Show, onCleanup } from "solid-js";
import "./style.css";

import {
  apiPrefix,
  request,
  type Project,
  type Session,
  type Detail,
} from "./api";
function App() {
  const [projects, setProjects] = createSignal<Project[]>([]),
    [project, setProject] = createSignal(""),
    [sessions, setSessions] = createSignal<Session[]>([]),
    [session, setSession] = createSignal(""),
    [agent, setAgent] = createSignal(""),
    [detail, setDetail] = createSignal<Detail>(),
    [error, setError] = createSignal(""),
    [connected, setConnected] = createSignal(false),
    [path, setPath] = createSignal(""),
    [draft, setDraft] = createSignal(""),
    [urgent, setUrgent] = createSignal(false),
    [busy, setBusy] = createSignal(false);
  const drafts = new Map<string, string>();
  let generation = 0,
    refreshing = false,
    dirty = false;
  const base = () => `/projects/${project()}/sessions`;
  const selected = () => sessions().find((s) => s.id === session());
  const loaded = () =>
    selected()?.residency === "loaded" && !selected()?.closed;
  function choose(p: string, s = "", a = "") {
    drafts.set(`${project()}/${session()}/${agent()}`, draft());
    generation++;
    if (p !== project()) setSessions([]);
    setWorkResult("");
    setProject(p);
    setSession(s);
    setAgent(a);
    setDetail(undefined);
    setDraft(drafts.get(`${p}/${s}/${a}`) || "");
    void refresh();
  }
  async function refresh() {
    if (refreshing) {
      dirty = true;
      return;
    }
    refreshing = true;
    const version = generation;
    try {
      const ps = await request<Project[]>("/projects");
      if (version !== generation) return;
      setProjects(ps);
      if (project()) {
        const ss = await request<Session[]>(base());
        if (version !== generation) return;
        setSessions(ss);
        if (session() && agent()) {
          const d = await request<Detail>(
            `${base()}/${session()}/agents/${agent()}`,
          );
          if (version === generation) setDetail(d);
        }
      }
      setConnected(true);
    } catch (e) {
      if (version === generation) {
        setError(String(e));
        setConnected(false);
      }
    } finally {
      refreshing = false;
      if (dirty) {
        dirty = false;
        void refresh();
      }
    }
  }
  async function action(fn: () => Promise<void>) {
    setBusy(true);
    setError("");
    try {
      await fn();
      await refresh();
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  }
  async function open() {
    await action(async () => {
      const p = await request<Project>("/projects", { path: path() });
      setPath("");
      choose(p.id);
    });
  }
  async function create() {
    const p = project();
    await action(async () => {
      const s = await request<Session>(`/projects/${p}/sessions`, {});
      if (project() === p) choose(p, s.id, s.root_agent_id);
    });
  }
  async function send() {
    if (!loaded() || !connected() || busy() || !draft().trim()) return;
    const text = draft(),
      p = project(),
      sid = session(),
      aid = agent(),
      key = `${p}/${sid}/${aid}`,
      suffix = detail()?.agent.status === "stopped" ? "start" : "messages";
    await action(async () => {
      await request(`/projects/${p}/sessions/${sid}/agents/${aid}/${suffix}`, {
        text,
        urgency: urgent() ? "urgent" : "normal",
      });
      if (drafts.get(key) === text) drafts.delete(key);
      if (
        project() === p &&
        session() === sid &&
        agent() === aid &&
        draft() === text
      )
        setDraft("");
    });
  }
  async function restore() {
    const endpoint = `${base()}/${session()}/restore`;
    await action(async () => {
      await request<Session>(endpoint, {});
    });
  }
  async function inspectWork(id: string) {
    const version = generation,
      endpoint = `${base()}/${session()}/work/${id}`;
    await action(async () => {
      const result = await request(endpoint);
      if (version === generation)
        setWorkResult(JSON.stringify(result, null, 2));
    });
  }
  const [workResult, setWorkResult] = createSignal("");
  const events = new EventSource(apiPrefix + "/events");
  events.addEventListener("ready", () => {
    void refresh();
  });
  events.addEventListener("changed", () => {
    void refresh();
  });
  events.onerror = () => setConnected(false);
  onCleanup(() => events.close());
  void refresh();
  return (
    <div class="app">
      <aside class="sidebar">
        <h1>
          ZenLoop <span>UI</span>
        </h1>
        <div class="connection">
          {connected() ? "● Connected" : "○ Reconnecting…"}
        </div>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void open();
          }}
        >
          <label for="project-path">Open directory</label>
          <input
            id="project-path"
            placeholder="/absolute/project/path"
            value={path()}
            onInput={(e) => setPath(e.currentTarget.value)}
          />
          <button disabled={busy() || !connected() || !path()}>
            Open project
          </button>
        </form>
        <For each={projects()}>
          {(p) => (
            <section class="project">
              <button
                class={
                  project() === p.id
                    ? "selected project-button"
                    : "project-button"
                }
                onClick={() => choose(p.id)}
              >
                {p.path.split("/").pop()} <small>{p.status}</small>
              </button>
              <Show when={project() === p.id}>
                <div class="path">{p.path}</div>
                <button
                  disabled={busy() || !connected()}
                  onClick={() => void create()}
                >
                  + New session
                </button>
                <For each={sessions()}>
                  {(s) => (
                    <button
                      class={
                        session() === s.id ? "selected session" : "session"
                      }
                      onClick={() => choose(p.id, s.id, s.root_agent_id)}
                    >
                      {s.id.slice(0, 12)}{" "}
                      {s.residency === "saved" ? "· saved" : ""}
                    </button>
                  )}
                </For>
                <button
                  class="subtle"
                  disabled={!connected() || busy()}
                  onClick={() => {
                    if (
                      confirm(
                        "Stop all project sessions? Saved conversations will be available when you reopen the project.",
                      )
                    )
                      void action(async () => {
                        await request(`/projects/${p.id}/close`, {});
                        choose("");
                      });
                  }}
                >
                  Close project
                </button>
              </Show>
            </section>
          )}
        </For>
      </aside>
      <main>
        <header>
          <strong>{detail()?.agent.name || "Your agent workspace"}</strong>
          <span>
            {selected()?.residency === "saved"
              ? "Saved session"
              : detail()?.agent.status ||
                "Select a project and create a session"}
          </span>
          <Show when={loaded() && detail()?.agent.active_task_id}>
            <button
              disabled={!connected() || busy()}
              onClick={() =>
                void action(async () => {
                  await request(
                    `${base()}/${session()}/tasks/${detail()!.agent.active_task_id}/cancel`,
                    {},
                  );
                })
              }
            >
              Stop task
            </button>
          </Show>
          <Show when={selected()?.residency === "saved"}>
            <button
              disabled={!connected() || busy()}
              onClick={() => void restore()}
            >
              Restore session
            </button>
          </Show>
          <Show when={loaded()}>
            <button
              class="subtle"
              disabled={!connected() || busy()}
              onClick={() =>
                void action(async () => {
                  await request(`${base()}/${session()}/close`, {});
                })
              }
            >
              Close session
            </button>
          </Show>
        </header>
        <Show when={error()}>
          <div role="alert" class="error">
            {error()}
          </div>
        </Show>
        <div class="conversation">
          <Show when={!session()}>
            <div class="welcome">
              <h2>A place to think and build.</h2>
              <p>
                Open a directory, start a session, and work with your agents.
              </p>
            </div>
          </Show>
          <For each={detail()?.messages || []}>
            {(m) => (
              <article>
                <Message value={m} />
              </article>
            )}
          </For>
          <Show when={detail()?.interrupted_messages?.length}>
            <section class="queue">
              <h3>Interrupted messages</h3>
              <For each={detail()?.interrupted_messages}>
                {(message) => <p>{message.text || "Message with attachments"}</p>}
              </For>
            </section>
          </Show>
          <Show when={detail()?.queued_messages?.length}>
            <section class="queue">
              <h3>Queued messages</h3>
              <For each={detail()?.queued_messages}>
                {(q) => (
                  <p>
                    {q.text} <small>{q.urgency}</small>
                  </p>
                )}
              </For>
            </section>
          </Show>
        </div>
        <Show when={session()}>
          <form
            class="composer"
            onSubmit={(e) => {
              e.preventDefault();
              void send();
            }}
          >
            <label for="message">
              Message {detail()?.agent.name || "agent"}
            </label>
            <textarea
              id="message"
              value={draft()}
              onInput={(e) => setDraft(e.currentTarget.value)}
              placeholder="What would you like to work on?"
            />
            <div>
              <label>
                <input
                  type="checkbox"
                  checked={urgent()}
                  onChange={(e) => setUrgent(e.currentTarget.checked)}
                />{" "}
                Urgent · next turn
              </label>
              <button
                disabled={
                  !connected() || busy() || !draft().trim() || !loaded()
                }
              >
                Send
              </button>
            </div>
          </form>
        </Show>
      </main>
      <aside class="work">
        <h2>Agents</h2>
        <For each={selected()?.agents || []}>
          {(a) => (
            <button
              class={agent() === a.id ? "selected" : ""}
              onClick={() => choose(project(), session(), a.id)}
            >
              {a.parent_id ? "↳ " : ""}
              {a.name}
              <small>{a.status}</small>
            </button>
          )}
        </For>
        <h2>Background work</h2>
        <For each={selected()?.background || []}>
          {(w) => (
            <div>
              <pre>{JSON.stringify(w, null, 2)}</pre>
              <button
                onClick={() =>
                  void inspectWork(String((w as { id: string }).id))
                }
              >
                Inspect result
              </button>
            </div>
          )}
        </For>
        <Show when={workResult()}>
          <pre>{workResult()}</pre>
        </Show>
      </aside>
    </div>
  );
}
function Message(props: { value: unknown }) {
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

render(() => <App />, document.getElementById("root")!);
