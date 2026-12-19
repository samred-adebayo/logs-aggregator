import {
  batch,
  createEffect,
  createMemo,
  createSignal,
  on,
  onCleanup,
  onMount,
  Show,
} from "solid-js";

import {
  SplitterPanel,
  SplitterResizeTrigger,
  SplitterRootProvider,
  useSplitter,
} from "@/components/ui/splitter/splitter";

import { type Container, getNewestLines, type Line } from "../api";
import { dayOf, type Range, zoneName } from "../time";
import { LineDetails } from "./line-details";
import { LineList, type LineListHandle } from "./line-list";
import { Failure, Message } from "./message";
import { RangeBar } from "./range-bar";

/** What has a use of its own for up and down. */
const USES_ARROWS =
  "input:not([type=checkbox]), textarea, select, [role=tree], [role=separator]";
/** What has a use of its own for Esc. */
const USES_ESCAPE = "input:not([type=checkbox], [type=radio]), textarea, select";

/**
 * One container's lines, and the details of one of them. It belongs to the container
 * it was made for: App makes a new one for each choice, and an answer that comes
 * later is dropped. So is an answer for a range that is no longer chosen.
 */
export function LogView(props: {
  container: Container;
  range: Range;
  onRange: (range: Range) => void;
  wrap: boolean;
  onWrap: (wrap: boolean) => void;
}) {
  // Oldest first, as shown. Undefined until the first answer.
  const [lines, setLines] = createSignal<Line[]>();
  const [next, setNext] = createSignal<string | null>(null);
  const [loading, setLoading] = createSignal(false);
  const [error, setError] = createSignal<string>();
  // Outlives a change of range, so that the title keeps it.
  const [image, setImage] = createSignal("");
  /** The line whose details are open. */
  const [chosen, setChosen] = createSignal<Line>();
  let list: LineListHandle | undefined;

  let wanted = new AbortController();
  onCleanup(() => wanted.abort());

  /** Reads the newest page first, and after that the page before the oldest line. */
  const load = async () => {
    if (loading()) return;
    const { signal } = wanted;
    batch(() => {
      setLoading(true);
      setError(undefined);
    });
    try {
      const page = await getNewestLines(props.container, props.range, next(), signal);
      if (signal.aborted) return;
      const show = () =>
        batch(() => {
          setLines((shown) => [...page.lines.toReversed(), ...(shown ?? [])]);
          setImage((shown) => lines()!.at(-1)?.image || shown);
          setNext(page.next);
          setLoading(false);
        });
      if (list) list.addAbove(show);
      else show();
    } catch (e) {
      if (signal.aborted) return;
      batch(() => {
        setError((e as Error).message);
        setLoading(false);
      });
    }
  };
  createEffect(
    on(
      () => props.range,
      () => {
        wanted.abort();
        wanted = new AbortController();
        list = undefined;
        batch(() => {
          setChosen(undefined);
          setLines(undefined);
          setNext(null);
          setLoading(false);
        });
        void load();
      },
    ),
  );

  // A page left open past midnight must not show yesterday's lines as today's.
  const [today, setToday] = createSignal(dayOf());
  const clock = setInterval(() => setToday(dayOf()), 60_000);
  onCleanup(() => clearInterval(clock));

  const position = createMemo(() => {
    const line = chosen();
    return line ? lines()!.indexOf(line) : -1;
  });
  const choose = (line: Line) => {
    list!.show(line, () => setChosen(line));
    // Keep the focus on the chosen line if it was in the list, and don't lose it
    // with a button that is now disabled.
    const focused = document.activeElement;
    if (!focused || focused === document.body || focused.matches(":disabled")) {
      list!.focus(line);
    } else if (list!.hasFocus()) list!.focus(line);
  };
  const close = () => {
    const line = chosen();
    if (!line) return;
    list!.relayout(() => setChosen(undefined));
    list!.focus(line);
  };
  /** The line before or after the chosen one, when there is one. */
  const neighbour = (by: 1 | -1) =>
    position() < 0 ? undefined : lines()![position() + by];
  const move = (by: 1 | -1) => {
    const line = neighbour(by);
    if (line) choose(line);
  };

  const onKeyDown = (event: KeyboardEvent) => {
    if (!chosen() || event.defaultPrevented) return;
    if (event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return;
    const at = event.target instanceof Element ? event.target : undefined;
    if (event.key === "Escape") {
      if (!at?.closest(USES_ESCAPE)) close();
    } else if (event.key === "ArrowUp" || event.key === "ArrowDown") {
      if (at?.closest(USES_ARROWS)) return;
      event.preventDefault(); // The list would scroll as well.
      move(event.key === "ArrowUp" ? -1 : 1);
    }
  };
  onMount(() => window.addEventListener("keydown", onKeyDown));
  onCleanup(() => window.removeEventListener("keydown", onKeyDown));

  const panels = createPanels(() => chosen() !== undefined);

  return (
    <SplitterRootProvider value={panels.splitter}>
      <SplitterPanel id="lines" class="flex min-h-0 flex-col">
        <header class="px-5 pt-4 pb-3.5">
          <h1 class="truncate font-heading text-[22px] leading-tight font-medium tracking-[-0.02em]">
            {props.container.container}
          </h1>
          {/* The space keeps the row's height until the image is known. */}
          <div class="truncate text-muted-foreground">{image() || "\u00a0"}</div>
          <Show when={!props.container.host}>
            <p class="text-muted-foreground">
              Some lines of this container have no host name, and they can't be read
              alone. These are its lines from every host.
            </p>
          </Show>
        </header>
        <RangeBar
          range={props.range}
          onRange={(range) => props.onRange(range)}
          today={today()}
          wrap={props.wrap}
          onWrap={(wrap) => {
            const change = () => props.onWrap(wrap);
            if (list) list.relayout(change);
            else change();
          }}
        />
        <Show
          when={lines()}
          fallback={
            <Show
              when={error()}
              fallback={
                <p role="status" class="px-5 py-4 text-muted-foreground">
                  Loading lines…
                </p>
              }
            >
              {(message) => (
                <div class="p-5">
                  <Failure onRetry={load}>{message()}</Failure>
                </div>
              )}
            </Show>
          }
        >
          {(shown) => (
            <Show
              when={shown().length > 0}
              fallback={
                <Message title="No lines">
                  {props.range.choice === "latest"
                    ? "The hub has no lines from this container."
                    : "The hub has no lines from this container in this time range."}
                </Message>
              }
            >
              <LineList
                ref={(handle) => (list = handle)}
                lines={shown()}
                chosen={chosen()}
                onChoose={(line) => (line === chosen() ? close() : choose(line))}
                today={today()}
                wrap={props.wrap}
                hasOlder={next() !== null}
                loading={loading()}
                error={error()}
                onLoadOlder={load}
              />
              <Footer lines={shown()} />
            </Show>
          )}
        </Show>
      </SplitterPanel>
      <Show when={chosen()}>
        {(line) => (
          <>
            <Show when={panels.beside()}>
              <SplitterResizeTrigger
                id="lines:details"
                aria-label="Resize line details"
                class="group z-2 hover:bg-border focus-visible:ring-0 data-dragging:bg-border"
              >
                <span class="z-1 h-9 w-1.25 flex-none rounded-[3px] bg-grip group-hover:bg-ring group-focus-visible:bg-ring group-data-dragging:bg-ring" />
              </SplitterResizeTrigger>
            </Show>
            <SplitterPanel
              id="details"
              class={
                panels.beside()
                  ? undefined
                  : "relative z-3 rounded-t-2xl border-t border-field-border shadow-[0_-12px_32px_rgba(27,31,46,.18)]"
              }
            >
              <LineDetails
                line={line()}
                showHost={!props.container.host}
                onPrevious={neighbour(-1) && (() => move(-1))}
                onNext={neighbour(1) && (() => move(1))}
                onClose={close}
              />
            </SplitterPanel>
          </>
        )}
      </Show>
    </SplitterRootProvider>
  );
}

function Footer(props: { lines: Line[] }) {
  /** Two zones when the clocks changed between the lines. */
  const zones = createMemo(() => [...new Set(props.lines.map((l) => zoneName(l.time)))]);
  return (
    <footer class="flex min-h-13.75 flex-wrap items-center justify-between gap-x-3.5 gap-y-2 border-t border-rule px-5 py-2.5 text-muted-foreground">
      <span>
        {props.lines.length === 1
          ? "1 line"
          : `${props.lines.length.toLocaleString("en")} lines, oldest first`}
      </span>
      <span>Times are local ({zones().join(", then ")})</span>
    </footer>
  );
}

/**
 * The list and, while a line is chosen, its details: beside the list with a divider
 * on a wide window, and under it at a fixed height on a narrower one. Neither opening
 * the details nor crossing that width makes the list anew.
 */
function createPanels(open: () => boolean) {
  const wide = window.matchMedia("(min-width: 1100px)");
  const [beside, setBeside] = createSignal(wide.matches);
  const onChange = () => setBeside(wide.matches);
  wide.addEventListener("change", onChange);
  onCleanup(() => wide.removeEventListener("change", onChange));

  // The width the reader gave the details, in pixels, for the next time they open.
  const [width, setWidth] = createSignal(440);
  const details = () =>
    beside()
      ? {
          minSize: "340px",
          maxSize: "680px",
          resizeBehavior: "preserve-pixel-size" as const,
        }
      : { minSize: "52%", maxSize: "52%" };
  // The list has no size of its own: "auto" leaves it what remains.
  const sizes = () => (open() ? ["auto", beside() ? `${width()}px` : "52%"] : ["auto"]);

  const splitter = useSplitter(() => ({
    orientation: beside() ? ("horizontal" as const) : ("vertical" as const),
    panels: [{ id: "lines" }, ...(open() ? [{ id: "details", ...details() }] : [])],
    defaultSize: sizes(),
    // Percent of the whole, about the 24 px of the design.
    keyboardResizeBy: 2,
    // The splitter shows the resize cursor outside the divider with a <style> element,
    // which the security policy blocks. This class does the same.
    onResizeStart: () => document.documentElement.classList.add("resizing"),
    onResizeEnd: ({ size }) => {
      document.documentElement.classList.remove("resizing");
      const root = document.getElementById(splitter().getRootProps().id as string);
      if (beside() && size[1] && root) setWidth((size[1] / 100) * root.clientWidth);
    },
  }));
  onCleanup(() => document.documentElement.classList.remove("resizing"));
  // On a change of direction the splitter would take the old height for a width.
  createEffect(on(beside, () => splitter().setSizes(sizes()), { defer: true }));

  return { splitter, beside };
}
