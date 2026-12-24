import { fireEvent, screen, waitFor } from "@solidjs/testing-library";
import { describe, expect, test } from "vite-plus/test";

import type { Line } from "./api";
import {
  hub,
  layOut,
  line,
  lineRequest,
  lineRequests,
  open,
  resized,
  row,
  rows,
  setWidth,
  texts,
} from "./test-page";

const SHOP = "/?host=vps-1&container=shop-api";
const addressOf = (target: Line) => `${SHOP}&range=around&at=${target.cursor}`;

const list = () => screen.getByRole("region", { name: "Lines" });
const newer = () => screen.queryByRole("button", { name: "Load newer lines" });
const older = () => screen.queryByRole("button", { name: "Load older lines" });
const marked = () => rows().filter((r) => r.getAttribute("aria-current") === "true");
const gone = () => screen.queryByText(/That line is no longer stored/);
const topOf = (element: Element) => element.getBoundingClientRect().top;

/** Answers the two requests around a line. Both lists are given oldest first. */
async function answer(
  before: Line[],
  after: Line[],
  { olderNext = null as string | null, newerNext = null as string | null } = {},
) {
  const down = await lineRequest({ order: "newest" });
  const up = await lineRequest({ order: "oldest" });
  down.reply({
    body: { lines: before.toReversed(), next: olderNext, position: "run.1" },
  });
  up.reply({ body: { lines: after, next: newerNext, position: "run.1" } });
  return [down, up] as const;
}
const reply = (
  request: { reply: (r: { body: unknown }) => void },
  lines: Line[],
  next: string | null = null,
) => request.reply({ body: { lines, next, position: "run.1" } });

const lines = (name: string, count: number) =>
  Array.from({ length: count }, (_, i) => line(`${name} ${i}`));

async function around(before: Line[], target: Line, after: Line[], more = {}) {
  open(addressOf(target));
  await hub.containers(["vps-1", "shop-api"]);
  await answer([...before, target], after, more);
  await waitFor(() => expect(list()).toBeTruthy());
}

describe("around a line", () => {
  test("asks for the line with those before it, and for those after it", async () => {
    const target = line("target");
    open(addressOf(target));
    const [down, up] = await answer([target], []);
    const [time, id] = target.cursor.split(".");
    expect(Object.fromEntries(down.url.searchParams)).toEqual({
      host: "vps-1",
      container: "shop-api",
      order: "newest",
      limit: "250",
      cursor: `${time}.${Number(id) + 1}`,
    });
    expect(Object.fromEntries(up.url.searchParams)).toEqual({
      host: "vps-1",
      container: "shop-api",
      order: "oldest",
      limit: "250",
      cursor: target.cursor,
    });
    expect(lineRequests()).toHaveLength(2);
  });

  test("marks the line, and opens with it in the middle", async () => {
    const before = lines("before", 40);
    const target = line("target");
    await around(before, target, lines("after", 40));
    expect(texts()).toHaveLength(81);
    expect(marked()).toEqual([row("target")]);
    layOut(
      list(),
      () => 300,
      () => 30,
    );
    resized();
    expect(topOf(row("target"))).toBe(135);
    // The list does not stick to the bottom afterwards.
    resized();
    expect(topOf(row("target"))).toBe(135);
    expect(screen.getByText(/^Around 18 Dec, 18:32$/)).toBeTruthy();
  });

  test("older and newer pages keep the lines in view in place", async () => {
    const [first, before] = [lines("first", 10), lines("before", 10)];
    const target = line("target");
    const [after, last] = [lines("after", 10), lines("last", 10)];
    await around(before, target, after, { olderNext: "1.1", newerNext: "2.2" });
    layOut(
      list(),
      () => 300,
      () => 30,
    );
    resized();
    const top = topOf(row("target"));

    fireEvent.click(newer()!);
    const up = await lineRequest({ cursor: "2.2" });
    expect(up.url.searchParams.get("order")).toBe("oldest");
    reply(up, last);
    await waitFor(() => expect(texts()).toHaveLength(31));
    resized();
    expect(topOf(row("target"))).toBe(top);
    expect(newer()).toBeNull();
    expect(texts().at(-1)).toBe("last 9");

    fireEvent.click(older()!);
    const down = await lineRequest({ cursor: "1.1" });
    expect(down.url.searchParams.get("order")).toBe("newest");
    reply(down, first.toReversed());
    await waitFor(() => expect(texts()).toHaveLength(41));
    expect(topOf(row("target"))).toBe(top);
    expect(older()).toBeNull();
    expect(texts()[0]).toBe("first 0");
  });

  test("goes on past 500 newer lines, a page at a time", async () => {
    const target = line("target");
    const after = lines("after", 750);
    await around([], target, after.slice(0, 250), { newerNext: "2.2" });
    fireEvent.click(newer()!);
    reply(await lineRequest({ cursor: "2.2" }), after.slice(250), "3.3");
    await waitFor(() => expect(texts()).toHaveLength(751));
    expect(marked()).toEqual([row("target")]);
    expect(newer()).toBeTruthy();
    expect(lineRequests({ cursor: "2.2" })[0]!.url.searchParams.get("limit")).toBe("500");
  });

  test("keeps the lines when newer ones fail to load, and tries again", async () => {
    const target = line("target");
    await around([], target, [], { newerNext: "2.2" });
    fireEvent.click(newer()!);
    (await lineRequest({ cursor: "2.2" })).reply({
      status: 500,
      body: { error: "internal error" },
    });
    expect((await screen.findByRole("alert")).textContent).toContain(
      "Newer lines did not load. internal error",
    );
    expect(texts()).toEqual(["target"]);
    fireEvent.click(newer()!);
    reply(await lineRequest({ cursor: "2.2" }, 1), [line("next")]);
    await waitFor(() => expect(texts()).toEqual(["target", "next"]));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  test("marks one line among those of the same time", async () => {
    const [a, target, b] = [line("a"), line("target"), line("b")];
    await around([a], target, [b]);
    expect(texts()).toEqual(["a", "target", "b"]);
    expect(marked()).toEqual([row("target")]);
    expect(gone()).toBeNull();
  });

  test("says when the line was deleted, and shows what is around", async () => {
    const [a, target, b] = [line("a"), line("target"), line("b")];
    open(addressOf(target));
    await answer([a], [b]);
    await waitFor(() => expect(texts()).toEqual(["a", "b"]));
    expect(gone()).toBeTruthy();
    expect(marked()).toEqual([]);
  });

  test("says when nothing is left around it", async () => {
    open(addressOf(line("target")));
    await answer([], []);
    expect(await screen.findByText("No lines around this one")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Show the latest lines" }));
    expect((await lineRequest({ cursor: null })).url.searchParams.get("limit")).toBe(
      "500",
    );
    expect(location.search).toBe("?host=vps-1&container=shop-api");
  });

  test("a failed load says so, and tries again", async () => {
    const target = line("target");
    open(addressOf(target));
    (await lineRequest({ order: "newest" })).reply({
      status: 500,
      body: { error: "internal error" },
    });
    expect((await screen.findByRole("alert")).textContent).toContain("internal error");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    reply(await lineRequest({ order: "newest" }, 1), [target]);
    reply(await lineRequest({ order: "oldest" }, 1), []);
    await waitFor(() => expect(texts()).toEqual(["target"]));
  });

  test("choosing a range leaves it", async () => {
    const target = line("target");
    await around([], target, [], { newerNext: "2.2" });
    fireEvent.click(screen.getByRole("radio", { name: "1 hour" }));
    const request = await lineRequest({ cursor: null });
    expect(request.url.searchParams.has("start")).toBe(true);
    reply(request, [target]);
    await waitFor(() => expect(newer()).toBeNull());
    await waitFor(() => expect(texts()).toEqual(["target"]));
    expect(marked()).toEqual([]);
    expect(location.search).not.toContain("at=");
  });

  test("“Go live” moves to Latest, and follows", async () => {
    const target = line("target");
    await around([], target, []);
    fireEvent.click(screen.getByRole("switch"));
    const request = await lineRequest({ cursor: null });
    expect(location.search).toBe("?host=vps-1&container=shop-api");
    reply(request, [target]);
    await hub.stream();
    expect(hub.streams).toHaveLength(1);
  });

  test("a line with no host name is looked for in every host", async () => {
    const target = line("target", { host: "" });
    open(`/?container=shop-api&range=around&at=${target.cursor}`);
    const [down, up] = await answer([target], []);
    expect(down.url.searchParams.has("host")).toBe(false);
    expect(up.url.searchParams.has("host")).toBe(false);
    await waitFor(() => expect(marked()).toHaveLength(1));
  });
});

describe("the keyboard", () => {
  test("the focus goes to the marked line", async () => {
    const target = line("target");
    await around([line("a")], target, [line("b")]);
    await waitFor(() =>
      expect(document.activeElement).toBe(row("target").querySelector("button")),
    );
    expect(row("target").querySelector("button")!.tabIndex).toBe(0);
  });

  test("but not when the reader has moved on", async () => {
    const target = line("target");
    open(addressOf(target));
    await hub.containers(["vps-1", "shop-api"]);
    const find = await screen.findByRole("textbox", { name: "Find a container" });
    find.focus();
    await answer([target], []);
    await waitFor(() => expect(list()).toBeTruthy());
    expect(document.activeElement).toBe(find);
  });

  test("the focus stays on the button for newer lines, then goes to the list", async () => {
    const target = line("target");
    await around([], target, [], { newerNext: "2.2" });
    newer()!.focus();
    fireEvent.click(newer()!);
    reply(await lineRequest({ cursor: "2.2" }), [line("b")], "3.3");
    await waitFor(() => expect(texts()).toHaveLength(2));
    expect(document.activeElement).toBe(newer());
    fireEvent.click(newer()!);
    reply(await lineRequest({ cursor: "3.3" }), [line("c")]);
    // Not by the button's name, which is another one while it loads.
    await waitFor(() => expect(texts()).toHaveLength(3));
    expect(newer()).toBeNull();
    expect(document.activeElement).toBe(list());
  });
});

describe("on a phone", () => {
  test("has both buttons, the mark, and its own name for the range", async () => {
    setWidth(390);
    const target = line("target");
    await around([], target, [], { olderNext: "1.1", newerNext: "2.2" });
    expect(marked()).toHaveLength(1);
    expect(older()).toBeTruthy();
    expect(newer()).toBeTruthy();
    const picker = screen.getByRole<HTMLSelectElement>("combobox", {
      name: "Time range",
    });
    expect(picker.selectedOptions[0]!.textContent).toBe("Around 18 Dec, 18:32");
    fireEvent.change(picker, { target: { value: "latest" } });
    expect(location.search).toBe("?host=vps-1&container=shop-api");
  });
});
