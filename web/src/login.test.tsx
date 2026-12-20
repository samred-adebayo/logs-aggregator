import { fireEvent, screen, within } from "@solidjs/testing-library";
import { afterEach, beforeEach, describe, expect, test, vi } from "vite-plus/test";

import { isExposed } from "./address";
import { logIn as sendPassword } from "./api";
import { hub, line, older, open, row, setWidth, texts } from "./test-page";

const SHOP = "/?host=vps-1&container=shop-api&range=1h";
const PASSWORD = "made-up for tests";

const field = () => screen.queryByLabelText<HTMLInputElement>("Password");
const banner = () => document.querySelector("[data-slot=connection-banner]");
/** The page behind the login: kept as it is, but out of sight. */
const behind = () => document.querySelector(".invisible");
const button = (name: string) => screen.queryByRole("button", { name });
const address = () => location.pathname + location.search;
const logins = () => hub.count("/api/login");
const refuse = { status: 401, body: { error: "log in first" } };

const type = (password: string) => {
  fireEvent.input(field()!, { target: { value: password } });
  fireEvent.submit(field()!.form!);
};
/** Types the password, and lets the hub answer the n-th login with yes. */
const logIn = async (n = 0) => {
  type(PASSWORD);
  hub.loggedIn = true;
  (await hub.request("/api/login", n)).reply({ body: { logged_in: true } });
  await vi.waitFor(() => expect(field()).toBeNull());
};

beforeEach(() => {
  hub.password = true;
  hub.loggedIn = false;
});

describe("the login", () => {
  test("comes before anything else, and leads to where the address says", async () => {
    open(SHOP);
    await vi.waitFor(() => expect(field()).toBeTruthy());
    expect(document.activeElement).toBe(field());
    expect(document.title).toBe("Log in · logs-aggregator");
    expect(behind()).toBeTruthy();
    expect(banner()).toBeNull();
    (await hub.request("/api/containers")).reply(refuse);
    (await hub.request("/api/lines")).reply(refuse);

    await logIn();
    const { init } = await hub.request("/api/login");
    expect(init.method).toBe("POST");
    expect(init.body).toBe(JSON.stringify({ password: PASSWORD }));
    expect(new Headers(init.headers).get("Content-Type")).toBe("application/json");
    // The requests that were refused are made again.
    (await hub.request("/api/containers", 1)).reply({
      body: { containers: [{ host: "vps-1", container: "shop-api" }] },
    });
    await hub.lines(1, [line("hello")]);
    expect(await screen.findByText("hello")).toBeTruthy();
    expect(behind()).toBeNull();
    expect(address()).toBe(SHOP);
    expect(document.title).toBe("shop-api · logs-aggregator");
    expect(button("Log out")).toBeTruthy();
  });

  test("shows nothing until the hub has said whether it is needed", () => {
    open();
    expect(behind()).toBeTruthy();
    expect(field()).toBeNull();
  });

  test("can be filled by a password manager", async () => {
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    const form = field()!.form!;
    expect(field()!.type).toBe("password");
    expect(field()!.autocomplete).toBe("current-password");
    expect(form.querySelector("[autocomplete=username]")).toBeTruthy();
    // Never GET, which would put the password in the address.
    expect(form.method).toBe("post");
    expect(fireEvent.submit(form)).toBe(false);
  });

  test("a wrong password says so, until it is changed", async () => {
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    type("wrong");
    (await hub.request("/api/login")).reply({
      status: 401,
      body: { error: "wrong password" },
    });
    const alert = await screen.findByText("Wrong password. Try again.");
    expect(alert.closest("[role=alert]")).toBeTruthy();
    expect(field()!.getAttribute("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(field());
    fireEvent.input(field()!, { target: { value: "x" } });
    expect(screen.queryByText("Wrong password. Try again.")).toBeNull();
    await logIn(1);
  });

  test("after too many tries it counts down, and asks nothing meanwhile", async () => {
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    type("wrong");
    (await hub.request("/api/login")).reply({
      status: 429,
      body: { error: "too many" },
      headers: { "Retry-After": "2" },
    });
    expect(
      await screen.findByText("Too many wrong tries. Wait 2 seconds.", {
        selector: "[aria-hidden]",
      }),
    ).toBeTruthy();
    expect((button("Log in") as HTMLButtonElement).disabled).toBe(true);
    type(PASSWORD);
    await vi.advanceTimersByTimeAsync(1000);
    expect(screen.getByText("Too many wrong tries. Wait 1 second.")).toBeTruthy();
    expect(logins()).toBe(1);
    await vi.advanceTimersByTimeAsync(1000);
    expect(screen.queryByText(/Too many wrong tries/)).toBeNull();
    expect((button("Log in") as HTMLButtonElement).disabled).toBe(false);
    await logIn(1);
  });

  test("a hub that can't be reached, and one that refuses, say different things", async () => {
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    hub.up = false;
    type(PASSWORD);
    expect(await screen.findByText(/^Can't reach the hub/)).toBeTruthy();
    hub.up = true;
    type(PASSWORD);
    (await hub.request("/api/login")).reply({
      status: 403,
      body: { error: "a proxy must pass on the Host header" },
    });
    expect(await screen.findByText("a proxy must pass on the Host header")).toBeTruthy();
    expect(screen.queryByText(/^Can't reach the hub/)).toBeNull();
  });

  test("a proxy that says the hub is down reads as a hub that can't be reached", async () => {
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    hub.up = false;
    hub.proxy = 502;
    type(PASSWORD);
    expect(await screen.findByText(/^Can't reach the hub/)).toBeTruthy();
    hub.up = true;
    await logIn();
  });

  test("a browser that drops the cookie is told why", async () => {
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    type(PASSWORD);
    (await hub.request("/api/login")).reply({ body: { logged_in: true } });
    expect(await screen.findByText(/did not keep the login.*HTTPS/)).toBeTruthy();
    expect(field()).toBeTruthy();
  });
});

describe("over plain http://", () => {
  // Vitest's jsdom environment puts its own instance here.
  const { jsdom } = globalThis as unknown as {
    jsdom: { reconfigure: (to: { url: string }) => void };
  };
  const home = location.href;
  afterEach(() => jsdom.reconfigure({ url: home }));

  test.each([
    ["http://logs.example.com", true],
    ["http://192.168.1.20:7071", true],
    ["http://127.0.0.1.example.com", true],
    ["http://localhost.example.com", true],
    ["https://logs.example.com", false],
    ["http://localhost:7071", false],
    ["http://127.0.0.1:7071", false],
    ["http://[::1]:7071", false],
  ])("%s: the password could be read is %s", (address, exposed) => {
    expect(isExposed(new URL(address))).toBe(exposed);
  });

  test("from another machine, no password is taken or sent", async () => {
    jsdom.reconfigure({ url: "http://logs.example.com/" });
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    const why = screen.getByText(/came over plain http/);
    expect(why.closest("[role=alert]")).toBeTruthy();
    expect(field()!.disabled).toBe(true);
    expect((button("Log in") as HTMLButtonElement).disabled).toBe(true);
    type(PASSWORD);
    await expect(sendPassword(PASSWORD)).rejects.toThrow(/HTTPS/);
    expect(logins()).toBe(0);
  });

  test("over HTTPS the login works", async () => {
    jsdom.reconfigure({ url: "https://logs.example.com/" });
    open();
    await vi.waitFor(() => expect(field()).toBeTruthy());
    expect(screen.queryByText(/came over plain http/)).toBeNull();
    await logIn();
  });
});

describe("a login that ends while the page is open", () => {
  async function withLines() {
    hub.loggedIn = true;
    open(SHOP);
    await hub.containers(["vps-1", "shop-api"], ["vps-1", "redis"]);
    await hub.lines(0, [line("second"), line("first")], "1.1");
    await screen.findByText("second");
  }

  test("is asked for again, and keeps the container, the range and the lines", async () => {
    await withLines();
    fireEvent.click(row("first"));
    await vi.waitFor(() => expect(row("first").matches("[data-chosen]")).toBe(true));
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    hub.loggedIn = false;
    hub.expired = true;
    fireEvent.click(older()!);
    (await hub.request("/api/lines", 1)).reply(refuse);
    await vi.waitFor(() => expect(field()).toBeTruthy());
    expect(behind()).toBeTruthy();
    expect(texts()).toEqual(["first", "second"]);
    // It is not a lost connection: no banner, and no new tries.
    expect(banner()).toBeNull();
    await vi.advanceTimersByTimeAsync(120_000);
    expect(hub.count("/api/lines")).toBe(2);
    // The keys belong to the login.
    fireEvent.keyDown(document.body, { key: "Escape" });
    fireEvent.keyDown(document.body, { key: "k", metaKey: true });
    expect(document.activeElement).toBe(field());

    await logIn();
    expect(address()).toBe(SHOP);
    const { url } = await hub.lines(2, [line("older")]);
    expect(url.searchParams.get("cursor")).toBe("1.1");
    await screen.findByText("older");
    expect(texts()).toEqual(["older", "first", "second"]);
    expect(row("first").matches("[data-chosen]")).toBe(true);
    expect(hub.count("/api/containers")).toBe(1);
  });

  test("after a lost connection, it is the login and no longer the banner", async () => {
    await withLines();
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    hub.up = false;
    fireEvent.click(older()!);
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    // The hub was restarted, so it knows no login any more.
    hub.up = true;
    hub.loggedIn = false;
    hub.expired = true;
    await vi.advanceTimersByTimeAsync(2000);
    (await hub.request("/api/lines", 1)).reply(refuse);
    await vi.waitFor(() => expect(field()).toBeTruthy());
    expect(banner()).toBeNull();
    await logIn();
    await hub.lines(2, [line("older")]);
    await screen.findByText("older");
  });

  test("a refusal that was on its way during the login does not ask again", async () => {
    hub.loggedIn = false;
    open(SHOP);
    (await hub.request("/api/containers")).reply(refuse);
    await vi.waitFor(() => expect(field()).toBeTruthy());
    await logIn();
    (await hub.request("/api/lines")).reply(refuse);
    await hub.lines(1, [line("hello")]);
    await screen.findByText("hello");
    expect(field()).toBeNull();
  });

  test("closes the phone's sheet, and opens it again", async () => {
    setWidth(390);
    await withLines();
    fireEvent.click(older()!);
    fireEvent.click(row("first"));
    await screen.findByRole("dialog");
    hub.loggedIn = false;
    hub.expired = true;
    (await hub.request("/api/lines", 1)).reply(refuse);
    await vi.waitFor(() => expect(field()).toBeTruthy());
    await vi.waitFor(() =>
      expect(document.querySelector("[role=dialog][data-state=open]")).toBeNull(),
    );
    await vi.waitFor(() => expect(document.activeElement).toBe(field()));
    await logIn();
    expect(within(await screen.findByRole("dialog")).getByText("first")).toBeTruthy();
  });
});

describe("logging out", () => {
  async function loggedIn(width = 1440) {
    setWidth(width);
    hub.loggedIn = true;
    open(width < 760 ? "/" : SHOP);
    await hub.containers(["vps-1", "shop-api"]);
    if (width >= 760) {
      await hub.lines(0, [line("secret line")]);
      await screen.findByText("secret line");
    }
    await screen.findByRole("button", { name: "Log out" });
  }

  test.each([1440, 390])(
    "at %i px ends the session and drops the lines",
    async (width) => {
      await loggedIn(width);
      fireEvent.click(button("Log out")!);
      const request = await hub.request("/api/logout");
      expect(request.init.method).toBe("POST");
      expect(field()).toBeNull(); // Not before the hub has ended it.
      hub.loggedIn = false;
      request.reply({ body: { logged_in: false } });
      await vi.waitFor(() => expect(field()).toBeTruthy());
      expect(behind()).toBeNull();
      expect(document.body.textContent).not.toContain("secret line");
      expect(document.body.textContent).not.toContain("shop-api");
      expect(banner()).toBeNull();
      const at = width < 760 ? "/" : SHOP;
      expect(address()).toBe(at);

      await logIn();
      expect(address()).toBe(at);
      (await hub.request("/api/containers", 1)).reply({
        body: { containers: [{ host: "vps-1", container: "shop-api" }] },
      });
      expect(await screen.findByRole("link", { name: "shop-api" })).toBeTruthy();
    },
  );

  test("that the hub refuses says that you are still logged in", async () => {
    await loggedIn();
    fireEvent.click(button("Log out")!);
    const answer = { status: 500, body: { error: "internal error" } };
    (await hub.request("/api/logout")).reply(answer);
    expect(
      await screen.findByText("You are still logged in. internal error"),
    ).toBeTruthy();
    expect(field()).toBeNull();
    expect(texts()).toEqual(["secret line"]);
  });

  test("without any answer does not claim to know", async () => {
    await loggedIn();
    hub.up = false;
    fireEvent.click(button("Log out")!);
    expect(await screen.findByText(/you may still be logged in/)).toBeTruthy();
    expect(screen.queryByText(/You are still logged in/)).toBeNull();
    expect(texts()).toEqual(["secret line"]);
  });

  test("whose answer was lost still shows the login", async () => {
    await loggedIn();
    fireEvent.click(button("Log out")!);
    const request = await hub.request("/api/logout");
    hub.loggedIn = false;
    request.reply({ status: 502, body: "a proxy's page" });
    await vi.waitFor(() => expect(field()).toBeTruthy());
    expect(document.body.textContent).not.toContain("secret line");
  });

  test("can be chosen after the hub failed to say whether there is a login", async () => {
    const fetch = hub.fetch;
    let broken = true;
    vi.stubGlobal("fetch", (input: string, init?: RequestInit) =>
      broken && input === "/api/session"
        ? Promise.resolve(Response.json({ error: "internal error" }, { status: 500 }))
        : fetch(input, init),
    );
    hub.loggedIn = true;
    open(SHOP);
    await hub.lines(0, [line("secret line")]);
    await screen.findByText("secret line");
    fireEvent.click(button("Log out")!);
    broken = false;
    hub.password = false;
    (await hub.request("/api/logout")).reply({ body: { logged_in: false } });
    // It turns out that there is none, so there is nothing to log in to.
    await vi.waitFor(() => expect(button("Log out")).toBeNull());
    expect(field()).toBeNull();
    expect(texts()).toEqual(["secret line"]);
  });

  describe("somewhere else", () => {
    const shown = () => document.body.textContent.includes("secret line");
    const again = () => document.dispatchEvent(new Event("visibilitychange"));
    const turn = (type: "pagehide" | "pageshow") =>
      window.dispatchEvent(new PageTransitionEvent(type, { persisted: true }));

    test("in another tab, drops the lines when this one is shown again", async () => {
      await loggedIn();
      again();
      await vi.waitFor(() => expect(hub.sessions).toBe(2));
      expect(field()).toBeNull();
      hub.loggedIn = false;
      again();
      await vi.waitFor(() => expect(field()).toBeTruthy());
      expect(shown()).toBe(false);
    });

    test("a login that ran out keeps the lines, out of sight", async () => {
      await loggedIn();
      hub.loggedIn = false;
      hub.expired = true;
      again();
      await vi.waitFor(() => expect(field()).toBeTruthy());
      expect(behind()).toBeTruthy();
      expect(shown()).toBe(true);
    });

    test("in another tab, drops the lines at once while following", async () => {
      await loggedIn();
      fireEvent.click(screen.getByRole("switch"));
      const stream = await hub.stream();
      stream.ready();
      await vi.waitFor(() => expect(screen.getByRole("switch").textContent).toBe("Live"));
      hub.loggedIn = false;
      stream.fail();
      await vi.waitFor(() => expect(field()).toBeTruthy());
      await vi.waitFor(() => expect(shown()).toBe(false));
    });

    test("and then Back never shows the lines", async () => {
      await loggedIn();
      turn("pagehide");
      expect(behind()).toBeTruthy();
      hub.loggedIn = false;
      turn("pageshow");
      expect(behind()).toBeTruthy();
      await vi.waitFor(() => expect(field()).toBeTruthy());
      expect(shown()).toBe(false);
    });

    test("Back shows the page as it was when the login still counts", async () => {
      await loggedIn();
      turn("pagehide");
      turn("pageshow");
      await vi.waitFor(() => expect(behind()).toBeNull());
      expect(shown()).toBe(true);
      expect(hub.count("/api/lines")).toBe(1);
    });

    test("Back without an answer starts again without the lines", async () => {
      await loggedIn();
      turn("pagehide");
      hub.up = false;
      turn("pageshow");
      await vi.waitFor(() => expect(behind()).toBeNull());
      expect(shown()).toBe(false);
    });
  });
});

test("after a login the focus returns to where it was", async () => {
  hub.loggedIn = true;
  open(SHOP);
  await hub.lines(0, [line("second"), line("first")], "1.1");
  await screen.findByText("second");
  fireEvent.click(older()!);
  const find = screen.getByRole("textbox", { name: "Find a container" });
  find.focus();
  hub.loggedIn = false;
  hub.expired = true;
  (await hub.request("/api/lines", 1)).reply(refuse);
  await vi.waitFor(() => expect(document.activeElement).toBe(field()));
  await logIn();
  await vi.waitFor(() => expect(document.activeElement).toBe(find));
});

test("a hub without a password shows no login and no “Log out”", async () => {
  hub.password = false;
  hub.loggedIn = true;
  open("/");
  await hub.containers(["vps-1", "web"]);
  await screen.findByRole("link", { name: "web" });
  expect(hub.sessions).toBe(1);
  expect(behind()).toBeNull();
  expect(field()).toBeNull();
  expect(button("Log out")).toBeNull();
});
