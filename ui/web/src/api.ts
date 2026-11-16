export type Project = { id: string; path: string; status: string };
export type Agent = {
  id: string;
  name: string;
  status: string;
  parent_id?: string;
  active_task_id?: string;
};
export type Session = {
  id: string;
  root_agent_id: string;
  closed: boolean;
  agents: Agent[];
  background: unknown[];
};
export type Detail = {
  agent: Agent;
  messages: unknown[];
  queued_messages: { id: string; text: string; urgency: string }[];
};
export async function request<T>(path: string, body?: unknown): Promise<T> {
  const r = await fetch("/api/v1" + path, {
    method: body === undefined ? "GET" : "POST",
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!r.ok) throw new Error(await r.text());
  return r.json();
}
