export const apiPrefix = "/api/v1";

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
  residency: "loaded" | "saved";
  agents: Agent[];
  background: unknown[];
};
export type ContextMessage = {
  id: string;
  kind?: string;
  message: unknown;
  runtime?: {
    key?: string;
    revision?: number;
    removed?: boolean;
    task_id?: string;
    model_call?: number;
  };
};
export type Detail = {
  agent: Agent;
  messages: ContextMessage[];
  interrupted_messages?: { id: string; text: string; urgency: string }[];
  queued_messages: { id: string; text: string; urgency: string }[];
};
export async function request<T>(path: string, body?: unknown): Promise<T> {
  const r = await fetch(apiPrefix + path, {
    method: body === undefined ? "GET" : "POST",
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!r.ok) throw new Error(await r.text());
  return r.json();
}
