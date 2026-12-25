import { fireEvent, screen, within } from "@solidjs/testing-library";
import { beforeEach, describe, expect, test, vi } from "vite-plus/test";

import { hub, layOut, line, older, open, resized, row, rows, setWide } from "./test-page";

const SHOP = "/?host=vps-1&container=shop-api";
const panel = () => screen.queryByRole("region", { name: "Line details" });
const inPanel = () => within(panel()!);
/** The text of the chosen line, as the list marks it. */
const chosen = () => {
  const marked = rows().filter((r) => r.hasAttribute("data-chosen"));
  expect(marked.length).toBeLessThan(2);
  return marked[0]?.lastElementChild!.textContent;
};
const press = (key: string, on: Element = document.activeElement!) =>
  fireEvent.keyDown(on, { key });
const button = (name: string) =>
  inPanel().getByRole<HTMLButtonElement>("button", { name });
const fields = () =>
  Object.fromEntries(
    [...panel()!.querySelectorAll("dt")].map((dt) => [
      dt.textContent,
      dt.nextElementSibling!.textContent,
    ]),
  );
const tree = () => inPanel().queryByRole("tree");

/** Opens the page with these lines, the oldest first. */
async function show(...shown: (string | ReturnType<typeof line>)[]) {
  open(SHOP);
  const lines = shown.map((l) => (typeof l === "string" ? line(l) : l));
  await hub.lines(0, lines.toReversed(), "1.1");
  await vi.waitFor(() => expect(rows()).toHaveLength(shown.length));
}

describe("line details", () => {
  test("open, switch to another line, and close", async () => {
    await show("a", "b");
    expect(panel()).toBeNull();
    fireEvent.click(row("a"));
    expect(chosen()).toBe("a");
    expect(inPanel().getByText("a")).toBeTruthy();
    fireEvent.click(row("b"));
    expect(chosen()).toBe("b");
    expect(inPanel().getByText("b")).toBeTruthy();
    fireEvent.click(row("b"));
    expect(panel()).toBeNull();
    fireEvent.click(row("a"));
    fireEvent.click(button("Close line details"));
    expect(panel()).toBeNull();
    expect(chosen()).toBeUndefined();
    expect(document.activeElement).toBe(row("a").querySelector("button"));
  });

  test("show what the hub knows about the line", async () => {
    await show("a");
    fireEvent.click(row("a"));
    expect(fields()).toEqual({
      "Local time": "2026-12-18 18:32:11.204",
      "UTC time": "2026-12-18T13:02:11.204000000Z",
      Stream: "stdout",
      "Compose service": "shop / api",
      "Container ID": "9051ada16ab9",
    });
  });

  test("leave out what is missing", async () => {
    await show(line("a", { container_id: "", compose_project: "", compose_service: "" }));
    fireEvent.click(row("a"));
    expect(Object.keys(fields())).toEqual(["Local time", "UTC time", "Stream"]);
  });

  test("name the host when the lines can come from several", async () => {
    open("/?container=web");
    await hub.lines(0, [
      line("from 2", { host: "vps-2" }),
      line("from none", { host: "" }),
    ]);
    await screen.findByText("from 2");
    fireEvent.click(row("from 2"));
    expect(fields().Host).toBe("vps-2");
    fireEvent.click(row("from none"));
    expect(fields()).not.toHaveProperty("Host");
  });

  test("Previous and Next stop at the first and last loaded line", async () => {
    await show("a", "b", "c");
    fireEvent.click(row("b"));
    button("Next line").focus();
    fireEvent.click(button("Next line"));
    expect(chosen()).toBe("c");
    expect(button("Next line").disabled).toBe(true);
    // The button that had the focus is disabled, so the line has it now.
    expect(document.activeElement).toBe(row("c").querySelector("button"));
    fireEvent.click(button("Previous line"));
    fireEvent.click(button("Previous line"));
    expect(chosen()).toBe("a");
    expect(button("Previous line").disabled).toBe(true);
    expect(button("Next line").disabled).toBe(false);
  });

  test("stay on the line when older lines are loaded", async () => {
    await show("b", "c");
    fireEvent.click(row("b"));
    fireEvent.click(older()!);
    await hub.lines(1, [line("a")]);
    await vi.waitFor(() => expect(rows()).toHaveLength(3));
    expect(chosen()).toBe("b");
    fireEvent.click(button("Previous line"));
    expect(chosen()).toBe("a");
  });

  test("a click that ends a text selection does not open them", async () => {
    await show("some text");
    document.getSelection()!.selectAllChildren(row("some text").lastElementChild!);
    fireEvent.mouseDown(row("some text"), { clientX: 10 });
    fireEvent.click(row("some text"), { detail: 1, clientX: 60 });
    expect(panel()).toBeNull();
    // The text is still selected while the next click on it is handled.
    fireEvent.mouseDown(row("some text"), { clientX: 20 });
    fireEvent.click(row("some text"), { detail: 1, clientX: 20 });
    document.getSelection()!.removeAllRanges();
    // The second click of a double click, which selects a word.
    fireEvent.click(row("some text"), { detail: 2 });
    expect(panel()).toBeTruthy();
  });

  test("going under the list keeps the same list", async () => {
    await show("a", "b");
    const list = screen.getByRole("region", { name: "Lines" });
    fireEvent.click(row("a"));
    expect(screen.getByRole("separator", { name: "Resize line details" })).toBeTruthy();
    setWide(false);
    expect(screen.queryByRole("separator")).toBeNull();
    expect(chosen()).toBe("a");
    setWide(true);
    expect(screen.getByRole("region", { name: "Lines" })).toBe(list);
  });
});

describe("keyboard", () => {
  test("up and down move, stop at the ends, and Esc closes", async () => {
    await show("a", "b", "c");
    press("ArrowDown", document.body);
    expect(chosen()).toBeUndefined();
    fireEvent.click(row("b"));
    press("ArrowDown");
    expect(chosen()).toBe("c");
    expect(document.activeElement).toBe(row("c").querySelector("button"));
    press("ArrowDown");
    expect(chosen()).toBe("c");
    press("ArrowUp");
    press("ArrowUp");
    press("ArrowUp");
    expect(chosen()).toBe("a");
    press("Escape");
    expect(panel()).toBeNull();
    expect(document.activeElement).toBe(row("a").querySelector("button"));
  });

  test("up and down are left to the tree, a field, the choices and the divider", async () => {
    await show("a", '{"x":{"y":1}}', "c");
    fireEvent.click(row('{"x":{"y":1}}'));
    const find = screen.getByRole("textbox", { name: "Find a container" });
    for (const on of [
      within(tree()!).getAllByRole("treeitem")[0]!,
      find,
      screen.getByRole("radio", { name: "Latest" }),
      screen.getByRole("separator"),
    ]) {
      press("ArrowDown", on);
      press("ArrowUp", on);
      press("ArrowUp", on);
      expect(chosen()).toBe('{"x":{"y":1}}');
    }
    press("Escape", find);
    expect(panel()).toBeTruthy();
    // A checkbox has no use for them, and a shortcut of the browser is not ours.
    fireEvent.keyDown(document.body, { key: "ArrowDown", metaKey: true });
    expect(chosen()).toBe('{"x":{"y":1}}');
    press("ArrowDown", screen.getByRole("checkbox", { name: "Wrap lines" }));
    expect(chosen()).toBe("c");
  });

  test("Tab reaches the lines as one stop", async () => {
    await show("a", "b", "c");
    const stops = () => rows().filter((r) => r.querySelector("button")!.tabIndex === 0);
    expect(stops()).toEqual([row("c")]);
    fireEvent.click(row("a"));
    expect(stops()).toEqual([row("a")]);
    press("Escape");
    expect(stops()).toEqual([row("a")]);
  });
});

test("the widest panel leaves the list room for the range choices", async () => {
  // The room for both in a window of 1100 px.
  const whole = 830;
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(
    () => new DOMRect(0, 0, whole, 980),
  );
  await show("a");
  fireEvent.click(row("a"));
  const divider = screen.getByRole("separator");
  divider.focus();
  for (let i = 0; i < 60; i++) press("ArrowLeft", divider);
  const width = () => {
    const grow = (id: string) =>
      Number(document.querySelector<HTMLElement>(`[data-id=${id}]`)!.style.flexGrow);
    return (grow("lines") / (grow("lines") + grow("details"))) * whole;
  };
  await vi.waitFor(() => expect(width()).toBeLessThan(450));
  expect(width()).toBeGreaterThan(439);
});

test("the focus returns to the line however the panel is closed", async () => {
  await show("a", "b");
  const time = row("a").querySelector("button")!;
  for (const close of [
    () => fireEvent.click(button("Close line details")),
    () => press("Escape"),
    () => fireEvent.click(row("a")),
  ]) {
    fireEvent.click(row("a"));
    button("Copy line").focus();
    close();
    expect(panel()).toBeNull();
    expect(document.activeElement).toBe(time);
  }
});

describe("JSON", () => {
  const items = () =>
    within(tree()!)
      .getAllByRole("treeitem")
      .map(
        (i) =>
          i.getAttribute("aria-label") ?? i.firstElementChild?.getAttribute("aria-label"),
      );

  test("is a tree, two levels open, with nothing that the line does not have", async () => {
    const text = '{"level":"info","items":[{"sku":"MUG-01"},{"sku":"TEE-04"}]}';
    await show(text);
    fireEvent.click(row(text));
    expect(items()).toEqual([
      "Object, expandable with 2 properties",
      'level: "info"',
      "items: Array(2), expandable with 2 properties",
      "0: Object, expandable with 1 property",
      "1: Object, expandable with 1 property",
    ]);
    fireEvent.click(within(tree()!).getByText("0"));
    await vi.waitFor(() => expect(items()).toContain('sku: "MUG-01"'));
  });

  test("Raw shows the text, and stays chosen on the next line", async () => {
    await show('{"a" : 1}', "plain", "[ 2 ]");
    fireEvent.click(row('{"a" : 1}'));
    expect(tree()).toBeTruthy();
    fireEvent.click(inPanel().getByRole("radio", { name: "Raw" }));
    await vi.waitFor(() => expect(tree()).toBeNull());
    expect(inPanel().getByText('{"a" : 1}')).toBeTruthy();
    fireEvent.click(button("Next line"));
    fireEvent.click(button("Next line"));
    expect(inPanel().getByText("[ 2 ]")).toBeTruthy();
  });

  test.each(["plain", 'INFO {"order":1}', '{"broken":', "12"])(
    "%s has no tree and no switch",
    async (text) => {
      await show(text);
      fireEvent.click(row(text));
      expect(tree()).toBeNull();
      expect(inPanel().queryByRole("radio")).toBeNull();
      expect(inPanel().getByText(text)).toBeTruthy();
    },
  );

  test("HTML in a value is shown as text, in the tree and in Raw", async () => {
    const text = '{"msg":"<script>alert(1)</script>"}';
    await show(text);
    fireEvent.click(row(text));
    expect(tree()!.textContent).toContain('"<script>alert(1)</script>"');
    fireEvent.click(inPanel().getByRole("radio", { name: "Raw" }));
    expect(await inPanel().findByText(text)).toBeTruthy();
    expect(document.body.querySelector("script")).toBeNull();
  });

  test("a stack is a text like any other", async () => {
    const text = '{"stack":"Error\\n\\n  at a"}';
    await show(text);
    fireEvent.click(row(text));
    expect(
      within(tree()!).getByText('"Error\\n\\n  at a"', { normalizer: (t) => t }),
    ).toBeTruthy();
  });

  test("that the tree cannot draw is shown as text", async () => {
    const text = '{"constructor":null}';
    await show(text, "b");
    fireEvent.click(row(text));
    expect(inPanel().getByText(/can't be drawn as a tree/)).toBeTruthy();
    expect(inPanel().getByText(text)).toBeTruthy();
    fireEvent.click(button("Next line"));
    expect(inPanel().getByText("b")).toBeTruthy();
  });
});

describe("Copy line", () => {
  const copied = vi.fn<(text: string) => Promise<void>>();
  beforeEach(() => {
    copied.mockReset().mockResolvedValue();
    vi.stubGlobal("navigator", { userAgent: "", clipboard: { writeText: copied } });
  });

  test("copies the line as the hub sent it, when the tree cannot be exact", async () => {
    const text = '{"id":12345678901234567890,"a":1,"a":2}';
    await show(text);
    fireEvent.click(row(text));
    expect(tree()).toBeTruthy();
    expect(inPanel().getByText(/^The tree differs from the line/).textContent).toBe(
      "The tree differs from the line: a number is too long and is rounded, and a key is " +
        "there more than once and only the last one is shown. Raw shows the line as it is.",
    );
    fireEvent.click(button("Copy line"));
    expect(copied.mock.calls).toEqual([[text]]);
    expect(await inPanel().findByRole("button", { name: "Copied" })).toBeTruthy();
  });

  test("keeps the spaces at the ends of the line", async () => {
    const text = "  \tindented, with a tail \t ";
    await show(text);
    fireEvent.click(row(text));
    fireEvent.click(button("Copy line"));
    expect(copied.mock.calls).toEqual([[text]]);
  });

  test.each([
    ['{"b":-0,"1":2}', "-0 is shown as 0, and keys that are whole numbers come first"],
    ['{"b":1,"1":2}', "keys that are whole numbers come first"],
  ])("the note above the tree of %s", async (text, note) => {
    await show(text);
    fireEvent.click(row(text));
    expect(inPanel().getByText(/^The tree differs/).textContent).toBe(
      `The tree differs from the line: ${note}. Raw shows the line as it is.`,
    );
  });

  test("says so when the browser refuses", async () => {
    copied.mockRejectedValue(new DOMException("no", "NotAllowedError"));
    await show("a", "b");
    fireEvent.click(row("a"));
    fireEvent.click(button("Copy line"));
    expect((await inPanel().findByRole("alert")).textContent).toContain("did not allow");
    fireEvent.click(button("Next line"));
    expect(inPanel().queryByRole("alert")).toBeNull();
  });
});

describe("the place in the list", () => {
  /** Twenty lines of 100 in a list of 400; every row is `tall` times as high. */
  async function layout() {
    await show(...Array.from({ length: 20 }, (_, i) => `line ${i}`));
    const list = screen.getByRole("region", { name: "Lines" });
    const size = { tall: 1, view: 400 };
    layOut(
      list,
      () => size.view,
      (r) => (r.hasAttribute("data-line") ? 100 * size.tall : 0),
    );
    resized();
    fireEvent.scroll(list);
    const scrollTo = (top: number) => {
      list.scrollTop = top;
      fireEvent.scroll(list);
    };
    const top = (text: string) => row(text).getBoundingClientRect().top;
    return { list, size, scrollTo, top };
  }
  const wrap = () =>
    fireEvent.click(screen.getByRole("checkbox", { name: "Wrap lines" }));

  test("is kept when rows change height, with no line chosen", async () => {
    const { list, size, scrollTo, top } = await layout();
    expect(list.scrollTop).toBe(1600);
    scrollTo(730);
    expect(top("line 7")).toBe(-30);
    wrap();
    size.tall = 0.5;
    resized();
    expect(top("line 7")).toBe(-30);
    fireEvent.scroll(list);
    wrap();
    size.tall = 2;
    resized();
    expect(top("line 7")).toBe(-30);
  });

  test("at the newest line stays there", async () => {
    const { list, size } = await layout();
    wrap();
    size.tall = 2;
    resized();
    expect(list.scrollTop).toBe(4000 - 400);
  });

  test("the chosen line stays where it was when the panel opens", async () => {
    const { list, size, top } = await layout();
    fireEvent.click(row("line 17"));
    // The list is narrower, so its lines wrap. That also moves it off the bottom.
    size.tall = 2;
    resized();
    expect(top("line 17")).toBe(100);
    fireEvent.scroll(list);
    wrap();
    size.tall = 1;
    resized();
    expect(top("line 17")).toBe(100);
  });

  test("the chosen line stays in view when the list gets shorter", async () => {
    const { size, top } = await layout();
    fireEvent.click(row("line 19"));
    size.view = 200;
    resized();
    expect(top("line 19")).toBe(100);
  });

  test("moving to another line brings it into view", async () => {
    const { scrollTo, top } = await layout();
    scrollTo(800);
    fireEvent.click(row("line 8"));
    press("ArrowUp");
    expect(top("line 7")).toBe(0);
    for (let i = 0; i < 4; i++) press("ArrowDown");
    expect(chosen()).toBe("line 11");
    expect(top("line 11")).toBeGreaterThanOrEqual(0);
    expect(top("line 11")).toBeLessThanOrEqual(300);
  });

  test("a chosen line that was scrolled away does not pull the reader back", async () => {
    const { list, size, scrollTo, top } = await layout();
    fireEvent.click(row("line 18"));
    scrollTo(300);
    size.tall = 2;
    resized();
    expect(top("line 3")).toBe(0);
    fireEvent.scroll(list);
    press("Escape");
    expect(top("line 3")).toBe(0);
  });

  describe("and the keyboard focus", () => {
    const time = (text: string) => row(text).querySelector("button")!;
    const stop = () => rows().find((r) => r.querySelector("button")!.tabIndex === 0);
    /** jsdom does not know what gave the focus, so a test says it. */
    const focusBy = (device: "keyboard" | "mouse") =>
      vi.spyOn(Element.prototype, "matches").mockImplementation(function (
        this: Element,
        selector: string,
      ) {
        if (selector === ":focus-visible") return device === "keyboard";
        return this.closest(selector) === this;
      });
    /** As `layout`, with a header of 30 that covers the first lines in view. */
    async function withHeader() {
      const page = await layout();
      const header = page.list.querySelector("thead")!;
      Object.defineProperty(header, "offsetHeight", { value: 30 });
      return page;
    }

    test("Tab goes to the first line whose time is not behind the header", async () => {
      const { scrollTo } = await withHeader();
      scrollTo(670);
      expect(stop()).toBe(row("line 7"));
      scrollTo(680);
      expect(stop()).toBe(row("line 8"));
    });

    test("Tab to a chosen line behind the header shows it", async () => {
      const { list, scrollTo, top } = await withHeader();
      scrollTo(600);
      fireEvent.click(row("line 8"));
      list.focus();
      scrollTo(790);
      expect(stop()).toBe(row("line 8"));
      focusBy("keyboard");
      time("line 8").focus();
      expect(top("line 8")).toBe(30);
      expect(list.scrollTop).toBe(770);
    });

    test("a mouse click on a time behind the header does not scroll", async () => {
      const { list, scrollTo } = await withHeader();
      scrollTo(790);
      focusBy("mouse");
      time("line 8").focus();
      expect(list.scrollTop).toBe(790);
    });

    test("Esc after scrolling away goes to a line in view", async () => {
      const { list, scrollTo } = await withHeader();
      fireEvent.click(row("line 18"));
      scrollTo(350);
      press("Escape");
      expect(document.activeElement).toBe(time("line 4"));
      expect(list.scrollTop).toBe(350);
    });

    test("Esc in the middle of a line too tall to fit shows its start", async () => {
      const { list, size, scrollTo, top } = await withHeader();
      fireEvent.click(row("line 18"));
      size.tall = 10;
      resized();
      scrollTo(3300);
      focusBy("keyboard");
      press("Escape");
      expect(document.activeElement).toBe(time("line 3"));
      expect(top("line 3")).toBe(30);
      expect(list.scrollTop).toBe(2970);
    });
  });
});
