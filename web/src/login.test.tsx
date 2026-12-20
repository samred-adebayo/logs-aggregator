import { fireEvent, screen, within } from "@solidjs/testing-library";
import { beforeEach, describe, expect, test, vi } from "vite-plus/test";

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

  test("that fails says that you are still logged in", async () => {
    await loggedIn();
    hub.up = false;
    fireEvent.click(button("Log out")!);
    expect(await screen.findByText(/You are still logged in/)).toBeTruthy();
    expect(field()).toBeNull();
    expect(texts()).toEqual(["secret line"]);
  });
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
