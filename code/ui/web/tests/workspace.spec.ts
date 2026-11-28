import { test, expect } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  await page.addInitScript(() => {
    class Events extends EventTarget {
      onerror: ((e: Event) => void) | null = null;
      constructor() {
        super();
        Object.defineProperty(window, "__events", {
          value: this,
          configurable: true,
        });
        setTimeout(() => this.dispatchEvent(new Event("ready")), 0);
      }
      close() {}
    }
    Object.defineProperty(window, "EventSource", { value: Events });
  });
  let secondLoaded = false;
  await page.route("**/api/v2/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    let body: unknown = {};
    if (path.endsWith("/projects"))
      body = [{ id: "p", path: "/work/demo", status: "running" }];
    else if (path.endsWith("/sessions"))
      body = [
        {
          id: "first-session",
          root_agent_id: "root-one",
          agents: [{ id: "root-one", name: "Root one", status: "idle" }],
          closed: false,
          residency: "loaded",
          background: [],
        },
        {
          id: "second-session",
          root_agent_id: "root-two",
          agents: [{ id: "root-two", name: "Root two", status: "idle" }],
          closed: !secondLoaded,
          residency: secondLoaded ? "loaded" : "saved",
          background: [],
        },
      ];
    else if (path === "/api/v2/projects/p/sessions/second-session/restore") {
      expect(route.request().method()).toBe("POST");
      secondLoaded = true;
    } else if (path.includes("/agents/")) {
      const second = path.includes("root-two");
      body = {
        agent: {
          id: second ? "root-two" : "root-one",
          name: second ? "Root two" : "Root one",
          status: "idle",
        },
        messages: [
          {
            id: "m",
            message: {
              role: "assistant",
              text: second ? "Second conversation" : "First conversation",
            },
          },
        ],
        queued_messages: [],
      };
    }
    await route.fulfill({ json: body });
  });
  await page.goto("/");
  await page.getByRole("button", { name: "demo running" }).click();
  await page.getByRole("button", { name: "first-sessio" }).click();
});

test("switches independent conversations and preserves drafts", async ({
  page,
}) => {
  await expect(
    page.getByText("First conversation", { exact: true }),
  ).toBeVisible();
  await page.getByLabel("Message Root one").fill("unfinished idea");
  await page.getByRole("button", { name: "second-sessi" }).click();
  await expect(
    page.getByText("Second conversation", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("First conversation", { exact: true }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "first-sessio" }).click();
  await expect(page.getByLabel("Message Root one")).toHaveValue(
    "unfinished idea",
  );
});

test("renders returned HTML as text", async ({ page }) => {
  await page.route("**/agents/root-one", (route) =>
    route.fulfill({
      json: {
        agent: { id: "root-one", name: "Root one", status: "idle" },
        messages: [
          {
            message: {
              role: "assistant",
              text: '<img src=x onerror="window.injected=true">',
            },
          },
        ],
        queued_messages: [],
      },
    }),
  );
  await page.getByRole("button", { name: "Root one idle" }).click();
  await expect(
    page.getByText('<img src=x onerror="window.injected=true">', {
      exact: true,
    }),
  ).toBeVisible();
  expect(await page.evaluate(() => Object.hasOwn(window, "injected"))).toBe(
    false,
  );
});

test("ignores an old detail response after selecting another session", async ({
  page,
}) => {
  let release!: () => void, entered!: () => void;
  const gate = new Promise<void>((resolve) => (release = resolve)),
    started = new Promise<void>((resolve) => (entered = resolve));
  await page.route("**/agents/root-one", async (route) => {
    entered();
    await gate;
    await route.fulfill({
      json: {
        agent: { id: "root-one", name: "Root one", status: "idle" },
        messages: [
          { message: { role: "assistant", text: "Stale first response" } },
        ],
        queued_messages: [],
      },
    });
  });
  await page.getByRole("button", { name: "Root one idle" }).click();
  await started;
  await page.getByRole("button", { name: "second-sessi" }).click();
  release();
  await expect(
    page.getByText("Second conversation", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Stale first response", { exact: true }),
  ).toHaveCount(0);
});

test("disconnection preserves drafts and disables send until refresh", async ({
  page,
}) => {
  await page.getByLabel("Message Root one").fill("keep this draft");
  await page.evaluate(() => {
    (
      window as unknown as { __events: { onerror: () => void } }
    ).__events.onerror();
  });
  await expect(
    page.getByRole("button", { name: "Send", exact: true }),
  ).toBeDisabled();
  await expect(page.getByLabel("Message Root one")).toHaveValue(
    "keep this draft",
  );
  await page.evaluate(() => {
    (window as unknown as { __events: EventTarget }).__events.dispatchEvent(
      new Event("ready"),
    );
  });
  await expect(
    page.getByRole("button", { name: "Send", exact: true }),
  ).toBeEnabled();
});

test("inspects saved history and resumes only after explicit restore", async ({
  page,
}) => {
  await page.getByRole("button", { name: "second-sessi · saved" }).click();
  await expect(
    page.getByText("Second conversation", { exact: true }),
  ).toBeVisible();
  await page.getByLabel("Message Root two").fill("continue the discussion");
  const send = page.getByRole("button", { name: "Send", exact: true });
  await expect(send).toBeDisabled();
  await page.getByRole("button", { name: "Restore session" }).click();
  await expect(send).toBeEnabled();
  await expect(page.getByLabel("Message Root two")).toHaveValue(
    "continue the discussion",
  );
  await expect(
    page.getByText("Second conversation", { exact: true }),
  ).toBeVisible();
});
