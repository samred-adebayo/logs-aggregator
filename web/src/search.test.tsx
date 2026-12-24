import { fireEvent, screen, waitFor, within } from "@solidjs/testing-library";
import { describe, expect, test, vi } from "vite-plus/test";

import type { Line } from "./api";
import {
  hub,
  line,
  lineRequest,
  lineRequests,
  open,
  rows,
  setWidth,
  sidebar,
} from "./test-page";

const ONE_HOST: [string, string][] = [
  ["vps-1", "shop-api"],
  ["vps-1", "redis"],
];
const TWO_HOSTS: [string, string][] = [
  ["vps-1", "shop-api"],
  ["vps-2", "web"],
];
/** 14:02 on 18 December here, as a cursor. */
const BACK_TO = `${Date.parse("2026-12-18T08:32:00Z")}000000.7`;

const link = () => screen.getByRole("link", { name: "Search lines" });
const field = () => screen.getByRole<HTMLInputElement>("searchbox");
const where = () =>
  screen.getByRole<HTMLSelectElement>("combobox", { name: "Search in" });
const type = (text: string) => fireEvent.input(field(), { target: { value: text } });
const enter = () => fireEvent.submit(screen.getByRole("search"));
const older = () => screen.queryByRole("button", { name: "Search older lines" });
const found = () => rows().map((r) => r.lastElementChild!.textContent);
const results = () => screen.getByRole("region", { name: "Results" });
const around = () => screen.getByRole("link", { name: "Show the lines around it" });
const sheet = () => screen.queryByRole("dialog", { name: "Line details" });
const press = (text: string) =>
  rows()
    .find((r) => r.lastElementChild!.textContent!.endsWith(text))!
    .querySelector("button")!;

async function at(address = "/?search=", containers = ONE_HOST) {
  open(address);
  await hub.containers(...containers);
  await waitFor(() => expect(field()).toBeTruthy());
}
/** Answers the n-th request of a search. */
const answer = async (n: number, lines: Line[], next: string | null = null) => {
  const request = await hub.lines(n, lines, next);
  await new Promise((done) => setTimeout(done, 0));
  return request;
};
/** Searches for `text` and answers with these lines, newest first. */
async function searched(
  lines: Line[],
  next: string | null = null,
  containers = ONE_HOST,
) {
  await at("/?search=x", containers);
  await answer(0, lines, next);
  await screen.findByRole("region", { name: "Matches" });
}
/** Follows the open result to its container, and answers both requests. */
async function toContainer(target: Line) {
  // The sheet of a phone draws its content a moment after it opens.
  await waitFor(() => expect(around()).toBeTruthy());
  fireEvent.click(around());
  (await lineRequest({ order: "newest", limit: "250" })).reply({
    body: { lines: [target], next: null, position: "run.1" },
  });
  (await lineRequest({ order: "oldest" })).reply({
    body: { lines: [], next: null, position: "run.1" },
  });
  await waitFor(() => expect(screen.getByRole("region", { name: "Lines" })).toBeTruthy());
}
const fakeTime = () =>
  vi.useFakeTimers({
    now: Date.parse("2026-12-18T13:02:40.500Z"),
    toFake: ["Date", "setTimeout", "clearTimeout"],
  });
const pass = (ms: number) => vi.advanceTimersByTimeAsync(ms);

describe("a search", () => {
  test("opens from the sidebar, with the tab named after it", async () => {
    open();
    await hub.containers(...ONE_HOST);
    fireEvent.click(await screen.findByRole("link", { name: "Search lines" }));
    expect(location.search).toBe("?search=");
    expect(link().getAttribute("aria-current")).toBe("page");
    expect(document.title).toBe("Search · logs-aggregator");
    expect(where().value).toBe("");
    expect(screen.getByRole("radio", { name: "Any time" })).toBeTruthy();
    expect(lineRequests()).toHaveLength(0);
  });

  test("has no link while the store is empty", async () => {
    open("/?search=x");
    await hub.containers();
    expect(await screen.findByText("No logs yet")).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Search lines" })).toBeNull();
    expect(screen.queryByRole("searchbox")).toBeNull();
  });

  test("looks in all containers, newest first, and names each", async () => {
    await at();
    type("x");
    enter();
    const { url } = await answer(0, [
      line("new x", { container: "redis" }),
      line("old x"),
    ]);
    expect(url.searchParams.get("text")).toBe("x");
    expect(url.searchParams.has("container")).toBe(false);
    expect(url.searchParams.has("host")).toBe(false);
    await waitFor(() => expect(found()).toEqual(["new x", "old x"]));
    expect(rows().map((r) => r.cells[2]!.textContent)).toEqual(["redis", "shop-api"]);
    expect(screen.getByRole("columnheader", { name: "Container" })).toBeTruthy();
  });

  test("looks in the one container that was chosen", async () => {
    await at("/?search=x", TWO_HOSTS);
    await answer(0, []);
    expect(
      [...where().querySelectorAll("optgroup")].map((g) => [
        g.label,
        ...[...g.children].map((o) => o.textContent),
      ]),
    ).toEqual([
      ["vps-1", "shop-api"],
      ["vps-2", "web"],
    ]);
    const web = [...where().options].find((o) => o.textContent === "web")!;
    fireEvent.change(where(), { target: { value: web.value } });
    const { url } = await lineRequest({ container: "web" });
    expect(url.searchParams.get("host")).toBe("vps-2");
    expect(url.searchParams.get("text")).toBe("x");
    expect(new URLSearchParams(location.search).get("container")).toBe("web");
  });

  test("lists a container from the address that the hub does not", async () => {
    await at("/?search=x&host=gone&container=old");
    expect(where().selectedOptions[0]!.textContent).toBe("old");
    expect((await lineRequest({ container: "old" })).url.searchParams.get("host")).toBe(
      "gone",
    );
  });

  test("shows the host when there is more than one", async () => {
    await searched([line("x", { host: "vps-2", container: "web" })], null, TWO_HOSTS);
    expect(rows()[0]!.cells[2]!.textContent).toBe("webvps-2");
    fireEvent.click(press("x"));
    const details = within(screen.getByRole("region", { name: "Line details" }));
    expect(details.getByText("Host")).toBeTruthy();
    expect(details.getByText("Container")).toBeTruthy();
  });

  test("leaves the host out when there is one", async () => {
    await searched([line("x")]);
    expect(rows()[0]!.cells[2]!.textContent).toBe("shop-api");
    fireEvent.click(press("x"));
    const details = within(screen.getByRole("region", { name: "Line details" }));
    expect(details.queryByText("Host")).toBeNull();
    expect(details.getByText("Container")).toBeTruthy();
  });

  test("shows HTML as text", async () => {
    const script = "<script>alert(1)</script>";
    await searched([line(script, { container: script })]);
    expect(found()).toEqual([script]);
    expect(rows()[0]!.cells[2]!.textContent).toBe(script);
    fireEvent.click(press(script));
    expect(document.body.querySelector("script")).toBeNull();
  });
});

describe("asking", () => {
  test("waits for a pause of 400 ms", async () => {
    await at();
    fakeTime();
    type("t");
    await pass(300);
    type("ti");
    await pass(399);
    expect(lineRequests()).toHaveLength(0);
    await pass(1);
    expect(lineRequests()).toHaveLength(1);
    expect(lineRequests({ text: "ti" })).toHaveLength(1);
  });

  test("Enter asks at once, and only once", async () => {
    await at();
    fakeTime();
    type("x");
    enter();
    expect(lineRequests({ text: "x" })).toHaveLength(1);
    await pass(1000);
    expect(lineRequests()).toHaveLength(1);
  });

  test("Enter asks again, with a preset counted from now", async () => {
    fakeTime();
    open("/?search=x&range=15m");
    await pass(0);
    await hub.containers(...ONE_HOST);
    await pass(0);
    expect(lineRequests()).toHaveLength(1);
    await pass(5 * 60_000);
    enter();
    expect(lineRequests().map((r) => r.url.searchParams.get("start"))).toEqual([
      "2026-12-18T12:47:00.000Z",
      "2026-12-18T12:52:00.000Z",
    ]);
  });

  test("an empty text asks nothing", async () => {
    await searched([line("x")]);
    fakeTime();
    type("");
    await pass(1000);
    enter();
    expect(lineRequests()).toHaveLength(1);
    expect(rows()).toHaveLength(0);
    expect(screen.getByText(/Type what to look for/)).toBeTruthy();
  });

  test("Enter that confirms a word of an input method does not search", async () => {
    await at();
    fakeTime();
    for (const more of [{ isComposing: true }, { keyCode: 229 }]) {
      // False: the key's own action, sending the form, was stopped.
      expect(fireEvent.keyDown(field(), { key: "Enter", ...more })).toBe(false);
    }
    expect(fireEvent.keyDown(field(), { key: "Enter" })).toBe(true);
    expect(field().maxLength).toBe(500);
    expect(field().getAttribute("enterkeyhint")).toBe("search");
  });

  test("an older answer that arrives late replaces nothing", async () => {
    await at();
    type("a");
    enter();
    type("ab");
    enter();
    await answer(1, [line("new ab")]);
    await waitFor(() => expect(found()).toEqual(["new ab"]));
    await answer(0, [line("old a")], BACK_TO);
    expect(found()).toEqual(["new ab"]);
    expect(older()).toBeNull();
  });

  test("an older answer does not end the newer one's loading", async () => {
    await at();
    type("a");
    enter();
    type("ab");
    enter();
    await answer(0, [line("old a")]);
    expect(rows()).toHaveLength(0);
    expect(screen.getByText("Searching…")).toBeTruthy();
  });

  test("an older error that arrives late says nothing", async () => {
    await at();
    type("a");
    enter();
    type("ab");
    enter();
    await answer(1, [line("new ab")]);
    (await lineRequest({ text: "a" })).reply({
      status: 500,
      body: { error: "too late" },
    });
    await new Promise((done) => setTimeout(done, 20));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(found()).toEqual(["new ab"]);
  });

  test("a new search cancels the request before it", async () => {
    await at();
    type("a");
    enter();
    const first = await lineRequest({ text: "a" });
    type("ab");
    enter();
    expect(first.signal.aborted).toBe(true);
  });
});

describe("what it says", () => {
  test("no line matches, with the text as typed", async () => {
    await at();
    type(" x ");
    enter();
    const { url } = await answer(0, []);
    expect(url.searchParams.get("text")).toBe(" x ");
    await waitFor(() =>
      expect(results().textContent).toContain("No lines contain “ x ”."),
    );
    expect(older()).toBeNull();
  });

  test("an empty page with more to read is not no result", async () => {
    await searched([], BACK_TO);
    expect(results().textContent).toContain(
      "No match yet, back to 14:02 on 18 December.",
    );
    expect(results().textContent).not.toContain("No lines contain");
    expect(older()).toBeTruthy();
    fireEvent.click(older()!);
    await answer(1, []);
    await waitFor(() => expect(results().textContent).toContain("No lines contain “x”."));
    expect(older()).toBeNull();
  });

  test("a page that ended early says how far it got, and offers more", async () => {
    fakeTime();
    open("/?search=x&range=1h");
    await pass(0);
    await hub.containers(...ONE_HOST);
    await pass(0);
    await hub.lines(0, [line("new x")], BACK_TO);
    await pass(0);
    expect(results().textContent).toContain("1 match, back to 14:02 on 18 December");
    await pass(5 * 60_000);
    fireEvent.click(older()!);
    await hub.lines(1, [line("old x")]);
    await pass(0);
    const [first, second] = lineRequests().map((r) => r.url.searchParams);
    expect(second!.get("cursor")).toBe(BACK_TO);
    expect(second!.get("start")).toBe(first!.get("start"));
    expect(found()).toEqual(["new x", "old x"]);
    expect(results().textContent).toContain("2 matches, newest first");
    expect(older()).toBeNull();
  });

  test("a first page that failed shows the hub's message, and tries again", async () => {
    await at("/?search=x");
    (await lineRequest({})).reply({ status: 500, body: { error: "internal error" } });
    expect((await screen.findByRole("alert")).textContent).toContain("internal error");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await answer(1, [line("x")]);
    await waitFor(() => expect(found()).toEqual(["x"]));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  test("a later page that failed keeps the results", async () => {
    await searched([line("new x")], BACK_TO);
    fireEvent.click(older()!);
    (await lineRequest({ cursor: BACK_TO })).reply({
      status: 500,
      body: { error: "internal error" },
    });
    expect((await screen.findByRole("alert")).textContent).toContain("internal error");
    expect(found()).toEqual(["new x"]);
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await answer(2, [line("old x")]);
    await waitFor(() => expect(found()).toEqual(["new x", "old x"]));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  test("a hub that is gone is asked again, and the results come", async () => {
    await at();
    hub.up = false;
    type("x");
    enter();
    expect(await screen.findByText("Waiting for the hub…")).toBeTruthy();
    hub.up = true;
    fireEvent.click(await screen.findByRole("button", { name: "Try now" }));
    await answer(0, [line("x")]);
    await waitFor(() => expect(found()).toEqual(["x"]));
  });
});

describe("the address", () => {
  test("a reload asks for the same search", async () => {
    await at("/?search=a%26b+%25&host=vps-1&container=shop-api&range=1h");
    const { url } = await lineRequest({});
    expect(url.searchParams.get("text")).toBe("a&b %");
    expect(url.searchParams.get("host")).toBe("vps-1");
    expect(url.searchParams.get("container")).toBe("shop-api");
    expect(url.searchParams.has("start")).toBe(true);
    expect(field().value).toBe("a&b %");
    expect(where().selectedOptions[0]!.textContent).toBe("shop-api");
    expect(screen.getByRole<HTMLInputElement>("radio", { name: "1 hour" }).checked).toBe(
      true,
    );
  });

  test("typing adds no history entries", async () => {
    open();
    await hub.containers(...ONE_HOST);
    fireEvent.click(await screen.findByRole("link", { name: "Search lines" }));
    const entries = history.length;
    fakeTime();
    for (const text of ["a", "ab", "abc"]) {
      type(text);
      await pass(400);
    }
    fireEvent.click(screen.getByRole("radio", { name: "1 hour" }));
    await pass(50);
    expect(history.length).toBe(entries);
    expect(location.search).toBe("?search=abc&range=1h");
  });

  test("a new range asks again with what is in the field", async () => {
    await searched([line("x")]);
    fakeTime();
    type("xy");
    fireEvent.click(screen.getByRole("radio", { name: "1 hour" }));
    await pass(1000);
    expect(lineRequests()).toHaveLength(2);
    expect(lineRequests({ text: "xy" })[0]!.url.searchParams.has("start")).toBe(true);
  });

  test("Back from a result's container shows the results, and asks nothing", async () => {
    const target = line("old x");
    open("/?search=x&range=1h");
    await hub.containers(...ONE_HOST);
    await answer(0, [line("new x"), target], BACK_TO);
    fireEvent.click(await waitFor(() => press("old x")));
    expect(around().getAttribute("href")).toContain("range=around");
    await toContainer(target);
    expect(new URLSearchParams(location.search).get("at")).toBe(target.cursor);
    expect(screen.queryByRole("searchbox")).toBeNull();
    const asked = lineRequests().length;
    history.back();
    await waitFor(() => expect(found()).toEqual(["new x", "old x"]));
    expect(location.search).toBe("?search=x&range=1h");
    expect(field().value).toBe("x");
    expect(older()).toBeTruthy();
    expect(lineRequests()).toHaveLength(asked);
    await waitFor(() => expect(document.activeElement).toBe(press("old x")));
  });

  test("around a line is not carried to another container or a new search", async () => {
    const target = line("x");
    await searched([target]);
    fireEvent.click(press("x"));
    await toContainer(target);
    fireEvent.click(within(sidebar()).getByRole("link", { name: "redis" }));
    expect(location.search).toBe("?host=vps-1&container=redis");
    history.back();
    await waitFor(() => expect(location.search).toContain("range=around"));
    fireEvent.click(link());
    expect(location.search).toBe("?search=");
  });
});

describe("on a phone", () => {
  test("the search is a screen of its own, and the arrow leaves it", async () => {
    setWidth(390);
    open();
    await hub.containers(...ONE_HOST);
    fireEvent.click(await screen.findByRole("link", { name: "Search lines" }));
    expect(screen.queryByRole("navigation", { name: "Containers" })).toBeNull();
    expect(screen.getByRole("combobox", { name: "Time range" }).textContent).toContain(
      "Any time",
    );
    fireEvent.click(screen.getByRole("link", { name: "Back to containers" }));
    await waitFor(() => expect(sidebar()).toBeTruthy());
    expect(location.search).toBe("");
  });

  test("names the container above each line", async () => {
    setWidth(390);
    await searched([line("x", { stream: "stderr" })]);
    expect(found()).toEqual(["shop-apistderrx"]);
    expect(screen.queryByRole("columnheader")).toBeNull();
  });

  test("Back closes the sheet first, and then leaves the search", async () => {
    setWidth(390);
    open();
    await hub.containers(...ONE_HOST);
    fireEvent.click(await screen.findByRole("link", { name: "Search lines" }));
    type("x");
    enter();
    await answer(0, [line("x")]);
    fireEvent.click(await waitFor(() => press("x")));
    await waitFor(() => expect(sheet()).toBeTruthy());
    await waitFor(() => expect(history.state?.sheet).toBe(true));
    history.back();
    await waitFor(() => expect(sheet()).toBeNull());
    expect(location.search).toBe("?search=x");
    history.back();
    await waitFor(() => expect(sidebar()).toBeTruthy());
  });

  test("from the sheet to the container, one Back leads to the results", async () => {
    setWidth(390);
    const target = line("x");
    await searched([target]);
    fireEvent.click(press("x"));
    await waitFor(() => expect(history.state?.sheet).toBe(true));
    await toContainer(target);
    expect(sheet()).toBeNull();
    await waitFor(() => expect(history.state?.fromSearch).toBeTruthy());
    await waitFor(() =>
      expect(document.activeElement).toBe(rows()[0]!.querySelector("button")),
    );
    history.back();
    await waitFor(() => expect(field()).toBeTruthy());
    expect(location.search).toBe("?search=x");
    await waitFor(() => expect(document.activeElement).toBe(press("x")));
  });

  test("the arrow of a result's container says that it goes back to them", async () => {
    setWidth(390);
    const target = line("x");
    await searched([target]);
    fireEvent.click(press("x"));
    await toContainer(target);
    expect(screen.queryByRole("link", { name: "Back to containers" })).toBeNull();
    const back = await screen.findByRole("link", { name: "Back to results" });
    // Until the sheet's entry is gone and the new one is there.
    await waitFor(() => expect(history.state?.fromSearch).toBeTruthy());
    expect(back.getAttribute("href")).toBe("/?search=x");
    fireEvent.click(back);
    await waitFor(() => expect(found()).toEqual(["shop-apix"]));
    await waitFor(() => expect(document.activeElement).toBe(press("x")));
    expect(lineRequests({ text: "x" })).toHaveLength(1);
  });
});

describe("the keyboard", () => {
  test("opening the search puts the focus in the field", async () => {
    open();
    await hub.containers(...ONE_HOST);
    const toSearch = await screen.findByRole("link", { name: "Search lines" });
    toSearch.focus();
    fireEvent.click(toSearch);
    expect(document.activeElement).toBe(field());
  });

  test("a reload leaves the focus alone", async () => {
    await at("/?search=x");
    expect(document.activeElement).toBe(document.body);
  });

  test("the focus stays in the field after a search", async () => {
    await at();
    field().focus();
    type("x");
    enter();
    await answer(0, [line("x")]);
    await waitFor(() => expect(found()).toEqual(["x"]));
    expect(document.activeElement).toBe(field());
  });

  test("on a phone, Enter moves it to the results", async () => {
    setWidth(390);
    await at();
    field().focus();
    type("x");
    enter();
    expect(document.activeElement).toBe(results());
  });

  test("it stays on the button for older lines, and then goes to the list", async () => {
    await searched([], BACK_TO);
    older()!.focus();
    fireEvent.click(older()!);
    await answer(1, [line("new x")], BACK_TO);
    await waitFor(() => expect(found()).toEqual(["new x"]));
    expect(document.activeElement).toBe(older());
    fireEvent.click(older()!);
    await answer(2, [line("old x")]);
    await waitFor(() => expect(older()).toBeNull());
    expect(document.activeElement).toBe(screen.getByRole("region", { name: "Matches" }));
  });

  test("from a result to its container, and Up and Down between results", async () => {
    const [newer, target] = [line("new x"), line("old x")];
    await searched([newer, target]);
    press("new x").focus();
    fireEvent.click(press("new x"));
    fireEvent.keyDown(document.activeElement!, { key: "ArrowDown" });
    expect(document.activeElement).toBe(press("old x"));
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "Line details" })).toBeNull();
    fireEvent.click(press("old x"));
    around().focus();
    expect(document.activeElement).toBe(around());
    await toContainer(target);
    await waitFor(() =>
      expect(document.activeElement).toBe(rows()[0]!.querySelector("button")),
    );
  });
});
