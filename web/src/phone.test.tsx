import { fireEvent, screen, waitFor, within } from "@solidjs/testing-library";
import { beforeEach, describe, expect, onTestFinished, test, vi } from "vite-plus/test";

import { hub, layOut, line, older, open, row, rows, setWidth } from "./test-page";

const SHOP = "/?host=vps-1&container=shop-api";
const sheet = () => screen.queryByRole("dialog", { name: "Line details" });
const list = () => screen.queryByRole("region", { name: "Lines" });
const containers = () => screen.queryByRole("navigation", { name: "Containers" });
const picker = () =>
  screen.getByRole<HTMLSelectElement>("combobox", { name: "Time range" });
const pick = (value: string) => fireEvent.change(picker(), { target: { value } });
const openSheet = async (text: string) => {
  const found = rows().find((r) => r.lastElementChild!.textContent!.endsWith(text))!;
  fireEvent.click(found);
  await waitFor(() => expect(sheet()).toBeTruthy());
};
const closed = () => waitFor(() => expect(sheet()).toBeNull());

/** Opens the lines from the container list, as a reader does. */
async function fromList() {
  open("/");
  await hub.containers(["vps-1", "shop-api"], ["vps-1", "redis"]);
  fireEvent.click(await screen.findByRole("link", { name: "shop-api" }));
  await hub.lines(0, [line("b"), line("a")]);
  await screen.findByText("a");
}
/** Opens the page at the lines, as a link does. */
async function fromLink(...newestFirst: ReturnType<typeof line>[]) {
  open(SHOP);
  await hub.containers(["vps-1", "shop-api"]);
  await hub.lines(0, newestFirst.length ? newestFirst : [line("b"), line("a")]);
  await waitFor(() => expect(list()).toBeTruthy());
}

beforeEach(() => setWidth(390));

describe("on a phone", () => {
  test("the containers and the lines are two screens", async () => {
    open("/");
    await hub.containers(["vps-1", "shop-api"]);
    await screen.findByRole("link", { name: "shop-api" });
    expect(screen.queryByRole("heading", { name: "Choose a container" })).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "shop-api" }));
    await hub.lines(0, [line("a")]);
    await screen.findByText("a");
    expect(containers()).toBeNull();
    expect(screen.getByText("vps-1", { selector: "header span" })).toBeTruthy();
  });

  test("the arrow and Back return to the containers, with the search kept", async () => {
    open("/");
    await hub.containers(["vps-1", "shop-api"], ["vps-1", "redis"]);
    await screen.findByRole("link", { name: "redis" });
    const find = () => screen.getByRole<HTMLInputElement>("textbox");
    fireEvent.input(find(), { target: { value: "shop" } });
    const entries = history.length;
    for (const leave of [
      () => fireEvent.click(screen.getByRole("link", { name: "Back to containers" })),
      () => history.back(),
    ]) {
      fireEvent.click(screen.getByRole("link", { name: "shop-api" }));
      await waitFor(() => expect(containers()).toBeNull());
      leave();
      await waitFor(() => expect(containers()).toBeTruthy());
      expect(location.search).toBe("");
      expect(find().value).toBe("shop");
    }
    // Going to and fro does not pile up entries that Back must go through.
    expect(history.length).toBeLessThanOrEqual(entries + 1);
  });

  test("the arrow shows the containers after opening a link", async () => {
    await fromLink();
    pick("1h");
    fireEvent.click(screen.getByRole("link", { name: "Back to containers" }));
    expect(containers()).toBeTruthy();
    expect(location.search).toBe("");
  });

  test("times show seconds, and stdout has no tag", async () => {
    await fromLink(line("bad", { stream: "stderr" }), line("good"));
    expect(rows().map((r) => [...r.cells].map((c) => c.textContent))).toEqual([
      ["18:32:11", "good"],
      ["18:32:11", "stderrbad"],
    ]);
    expect(screen.queryByRole("columnheader")).toBeNull();
  });

  test("the range is the phone's own picker, with the fields of Custom", async () => {
    await fromLink();
    expect([...picker().options].map((o) => o.textContent)).toEqual([
      "Latest",
      "Last 15 min",
      "Last hour",
      "Last 24 hours",
      "Custom",
    ]);
    expect(picker().value).toBe("latest");
    pick("15m");
    expect((await hub.request("/api/lines", 1)).url.searchParams.has("start")).toBe(true);
    pick("custom");
    const { url } = await hub.request("/api/lines", 2);
    expect(url.searchParams.has("end")).toBe(true);
    const from = screen.getByLabelText("From");
    expect(
      from.compareDocumentPosition(picker()) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(new URLSearchParams(location.search).get("range")).toBe("custom");
  });

  test("a reload keeps the range in the picker", async () => {
    open(`${SHOP}&range=24h`);
    await hub.request("/api/lines");
    expect(picker().value).toBe("24h");
  });

  test("HTML is shown as text, in the list and in the sheet", async () => {
    const script = "<script>alert(1)</script>";
    await fromLink(line(script));
    expect(rows()[0]!.lastElementChild!.textContent).toBe(script);
    await openSheet(script);
    expect(within(sheet()!).getByText(script)).toBeTruthy();
    expect(document.body.querySelector("script")).toBeNull();
  });
});

describe("the sheet", () => {
  test("shows the details, without previous and next", async () => {
    await fromLink();
    await openSheet("a");
    expect(within(sheet()!).getByText("2026-12-18T13:02:11.204000000Z")).toBeTruthy();
    expect(within(sheet()!).queryByRole("button", { name: "Next line" })).toBeNull();
    fireEvent.click(within(sheet()!).getByRole("button", { name: "Close line details" }));
    await closed();
    expect(list()).toBeTruthy();
    await waitFor(() => expect(history.state).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(rows()[0]!.querySelector("button")),
    );
  });

  test("a swipe that began on scrolled text leaves it open", async () => {
    await fromLink();
    await openSheet("a");
    const body = sheet()!.querySelector(
      "[class*=overflow-y-auto], [class*=overflow-auto]",
    )!;
    const text = body.querySelector("*")!;
    fireEvent.pointerDown(text);
    expect(body.hasAttribute("data-no-drag")).toBe(false);
    body.scrollTop = 40;
    fireEvent.pointerDown(text);
    expect(body.hasAttribute("data-no-drag")).toBe(true);
    body.scrollTop = 0;
    fireEvent.pointerDown(text);
    expect(body.hasAttribute("data-no-drag")).toBe(false);
  });

  test("opens a tree one level deep", async () => {
    const text = '{"items":[{"sku":"MUG-01"}]}';
    await fromLink(line(text));
    await openSheet(text);
    expect(within(sheet()!).getAllByRole("treeitem")).toHaveLength(2);
  });

  test("Back closes it first, and then shows the containers", async () => {
    await fromList();
    const asked = hub.asked.length;
    await openSheet("a");
    await waitFor(() => expect(history.state).toEqual({ sheet: true }));
    history.back();
    await closed();
    expect(list()).toBeTruthy();
    expect(location.search).toContain("shop-api");
    history.back();
    await waitFor(() => expect(containers()).toBeTruthy());
    expect(hub.asked).toHaveLength(asked);
  });

  test("leaves no entry behind when it is closed another way", async () => {
    await fromList();
    for (const text of ["a", "b"]) {
      await openSheet(text);
      fireEvent.keyDown(document.activeElement!, { key: "Escape" });
      await closed();
      await waitFor(() => expect(history.state).toEqual({ fromList: true }));
    }
    history.back();
    await waitFor(() => expect(containers()).toBeTruthy());
  });

  test("a reload with it open takes one Back less", async () => {
    history.replaceState(null, "", "/");
    history.pushState({ fromList: true }, "", SHOP);
    history.pushState({ sheet: true }, "");
    // As `open` does, but without touching the entry.
    const { App } = await import("./App");
    const { render } = await import("@solidjs/testing-library");
    render(() => <App />);
    await waitFor(() => expect(history.state).toEqual({ fromList: true }));
    expect(sheet()).toBeNull();
    history.back();
    await waitFor(() => expect(containers()).toBeTruthy());
  });
});

describe("a change of width", () => {
  test("keeps the lines and the open line, and asks for nothing", async () => {
    setWidth(1440);
    await fromLink();
    fireEvent.click(row("a"));
    const [before, asked] = [list(), hub.asked.length];
    const details = () =>
      screen.getAllByRole("region", { name: "Line details", hidden: true });
    for (const width of [1000, 390, 1000, 1440, 390, 1440]) {
      setWidth(width);
      // The sheet says that it is closed only after it has slid out.
      await new Promise((done) => setTimeout(done, 50));
      expect(Boolean(sheet())).toBe(width < 760);
      expect(details()).toHaveLength(1);
      expect(rows().map((r) => r.hasAttribute("data-chosen"))).toEqual([true, false]);
      expect(history.state?.sheet === true).toBe(width < 760);
    }
    expect(list()).toBe(before);
    expect(hub.asked).toHaveLength(asked);
  });

  test("the focus goes from the sheet to its line, or stays in the details", async () => {
    await fromLink();
    // It is gone in the wide layout, so the browser can't give the focus back to it.
    picker().focus();
    await openSheet("a");
    await waitFor(() => expect(sheet()!.contains(document.activeElement)).toBe(true));
    setWidth(1440);
    await waitFor(() =>
      expect(document.activeElement).toBe(row("a").querySelector("button")),
    );
  });

  test("the focus goes to the open line, not one whose sheet was closed", async () => {
    await fromLink();
    await openSheet("a");
    fireEvent.click(within(sheet()!).getByRole("button", { name: "Close line details" }));
    await closed();
    await waitFor(() => expect(history.state).toBeNull());
    await openSheet("b");
    await waitFor(() => expect(sheet()!.contains(document.activeElement)).toBe(true));
    setWidth(1440);
    await waitFor(() =>
      expect(document.activeElement).toBe(row("b").querySelector("button")),
    );
  });

  test("the focus goes to the open line also when its time is behind the header", async () => {
    await fromLink(line("d"), line("c"), line("b"), line("a"));
    const lines = screen.getByRole("region", { name: "Lines" });
    layOut(
      lines,
      () => 150,
      (r) => (r.hasAttribute("data-line") ? 100 : 0),
    );
    // The wide layout has a header over the lines, and jsdom has no heights.
    Object.defineProperty(HTMLTableSectionElement.prototype, "offsetHeight", {
      configurable: true,
      get(this: HTMLElement) {
        return this.tagName === "THEAD" ? 30 : 0;
      },
    });
    onTestFinished(() => {
      delete (HTMLTableSectionElement.prototype as { offsetHeight?: number })
        .offsetHeight;
    });
    lines.scrollTop = 100;
    fireEvent.scroll(lines);
    await openSheet("b");
    await waitFor(() => expect(sheet()!.contains(document.activeElement)).toBe(true));
    setWidth(1440);
    await waitFor(() => expect(lines.contains(document.activeElement)).toBe(true));
    expect(document.activeElement).toBe(row("b").querySelector("button"));
  });

  test("keeps a range chosen while the sheet's entry goes away", async () => {
    await fromLink();
    await openSheet("a");
    await waitFor(() => expect(history.state).toEqual({ sheet: true }));
    setWidth(1440);
    // Right after it, before the browser has gone back.
    fireEvent.click(screen.getByRole("radio", { name: "1 hour" }));
    await waitFor(() => expect(location.search).toContain("range=1h"));
    await waitFor(() => expect(history.state?.sheet).toBeUndefined());
    expect(screen.getByRole<HTMLInputElement>("radio", { name: "1 hour" }).checked).toBe(
      true,
    );
  });

  test("the focus goes from the divider to the line", async () => {
    setWidth(1440);
    await fromLink();
    fireEvent.click(row("a"));
    screen.getByRole("separator").focus();
    setWidth(1000);
    await waitFor(() =>
      expect(document.activeElement).toBe(row("a").querySelector("button")),
    );
  });
});

test("older lines load on a phone too", async () => {
  open(SHOP);
  await hub.lines(0, [line("b")], "1.1");
  await screen.findByText("b");
  fireEvent.click(older()!);
  await hub.lines(1, [line("a")]);
  await vi.waitFor(() => expect(rows()).toHaveLength(2));
});
