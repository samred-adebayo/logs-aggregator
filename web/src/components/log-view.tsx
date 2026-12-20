import ChevronLeftIcon from "lucide-solid/icons/chevron-left";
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

import { Button } from "@/components/ui/button/button";
import { Drawer, DrawerContent } from "@/components/ui/drawer/drawer";
import {
  SplitterPanel,
  SplitterResizeTrigger,
  SplitterRootProvider,
  useSplitter,
} from "@/components/ui/splitter/splitter";
import { cn } from "@/lib/utils";

import { LIST_ADDRESS } from "../address";
import { type Container, getNewestLines, type Line } from "../api";
import type { Connection } from "../connection";
import { createMinWidth } from "../media";
import { dayOf, LATEST, type Range, zoneName } from "../time";
import { ConnectionBanner } from "./connection-banner";
import { LineDetails } from "./line-details";
import { LineList, type LineListHandle } from "./line-list";
import { loginField } from "./login";
import { Failure, Message, pill } from "./message";
import { PhoneRangeBar, RangeBar } from "./range-bar";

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
  connection: Connection;
  /** The whole screen of a phone: the range at the bottom, the details in a sheet. */
  phone: boolean;
  /** Returns to the container list. */
  onBack: () => void;
  /** Hears how to close the sheet when it opens, and undefined when it is closed. */
  onSheet: (close: (() => void) | undefined) => void;
}) {
  // Oldest first, as shown. Undefined until the first answer.
  const [lines, setLines] = createSignal<Line[]>();
  // The lines are from the range before, and those of the chosen one are on their way.
  // They stay readable if the hub turns out to be gone, and are hidden until then.
  const [stale, setStale] = createSignal(false);
  // Counts the ranges that were loaded: each gets a list of its own.
  const [loaded, setLoaded] = createSignal(0);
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

  const dropLines = () => {
    list = undefined;
    setChosen(undefined);
    setLines(undefined);
    setStale(false);
    setLoaded((n) => n + 1);
  };

  /** Reads the newest page first, and after that the page before the oldest line. */
  const load = async () => {
    if (loading()) return;
    const { signal } = wanted;
    const first = stale() || !lines();
    // Asked for again as they are now, however long the hub is away.
    const { container, range } = props;
    const cursor = next();
    batch(() => {
      setLoading(true);
      setError(undefined);
    });
    try {
      const page = await props.connection.run(
        () => getNewestLines(container, range, cursor, signal),
        signal,
      );
      if (signal.aborted) return;
      const show = () =>
        batch(() => {
          if (first) dropLines();
          setLines((shown) => [...page.lines.toReversed(), ...(shown ?? [])]);
          setImage((shown) => lines()!.at(-1)?.image || shown);
          setNext(page.next);
          setLoading(false);
        });
      if (first || !list) show();
      else list.addAbove(show);
    } catch (e) {
      if (signal.aborted) return;
      batch(() => {
        if (first) dropLines();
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
        batch(() => {
          if (lines()?.length) {
            setChosen(undefined);
            setStale(true);
          } else dropLines();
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
    // The sheet holds the focus until it is closed, and gives it back itself.
    if (props.phone) lastChosen = line;
    else list!.focus(line);
  };
  let lastChosen: Line | undefined;
  /** The line before or after the chosen one, when there is one. */
  const neighbour = (by: 1 | -1) =>
    position() < 0 ? undefined : lines()![position() + by];
  const move = (by: 1 | -1) => {
    const line = neighbour(by);
    if (line) choose(line);
  };

  const onKeyDown = (event: KeyboardEvent) => {
    if (!chosen() || event.defaultPrevented || props.connection.locked()) return;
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

  // Closed under the login, because it would lie over it and keep the focus. The line
  // stays chosen, so the sheet opens again afterwards.
  const inSheet = () =>
    props.phone && chosen() !== undefined && !props.connection.locked();
  // In an effect: the sheet's entry in the history follows from what is shown.
  createEffect(() => props.onSheet(inSheet() ? close : undefined));
  onCleanup(() => props.onSheet(undefined));
  /** The line in the sheet, which still shows it while it slides out. */
  const sheetLine = createMemo<Line | undefined>((before) => chosen() ?? before);

  const panels = createPanels(() => !props.phone && chosen() !== undefined);

  const lost = () => props.connection.lost();
  /** Old lines show only once it is clear that the new ones don't come. */
  const showsLines = () => lines() !== undefined && (!stale() || lost());
  const chooseRange = (range: Range) => props.onRange(range);

  return (
    <SplitterRootProvider value={panels.splitter}>
      <SplitterPanel id="lines" class="flex min-h-0 flex-col">
        <Show
          when={props.phone}
          fallback={
            <>
              <header class="flex-none px-5 pt-4 pb-3.5">
                <h1 class="truncate font-heading text-[22px] leading-tight font-medium tracking-[-0.02em]">
                  {props.container.container}
                </h1>
                {/* The space keeps the row's height until the image is known. */}
                <div class="truncate text-muted-foreground">{image() || "\u00a0"}</div>
                <Show when={!props.container.host}>
                  <NoHostNote />
                </Show>
              </header>
              <RangeBar
                range={props.range}
                onRange={chooseRange}
                today={today()}
                wrap={props.wrap}
                onWrap={(wrap) => {
                  const change = () => props.onWrap(wrap);
                  if (list) list.relayout(change);
                  else change();
                }}
              />
            </>
          }
        >
          <PhoneHeader container={props.container} onBack={() => props.onBack()} />
        </Show>
        <ConnectionBanner connection={props.connection} />
        <Show when={!showsLines()}>
          <Show
            when={error()}
            fallback={
              <p role="status" class="flex-1 px-5 py-4 text-muted-foreground max-md:px-3">
                {lost() ? "Waiting for the hub…" : "Loading lines…"}
              </p>
            }
          >
            {(message) => (
              <div class="flex-1 p-5 max-md:p-3">
                <Failure onRetry={load}>{message()}</Failure>
              </div>
            )}
          </Show>
        </Show>
        {/* Keyed: each range gets a new list, which opens at its newest line. */}
        <Show when={lines() && loaded()} keyed>
          <div hidden={!showsLines()} class="flex min-h-0 flex-1 flex-col">
            <Show
              when={lines()!.length > 0}
              fallback={
                <NoLines
                  container={props.container.container}
                  range={props.range}
                  onLatest={() => chooseRange(LATEST)}
                />
              }
            >
              <LineList
                ref={(handle) => (list = handle)}
                lines={lines()!}
                chosen={chosen()}
                onChoose={(line) => (line === chosen() ? close() : choose(line))}
                today={today()}
                wrap={props.wrap}
                phone={props.phone}
                hasOlder={next() !== null}
                loading={loading()}
                error={error()}
                onLoadOlder={load}
              />
            </Show>
            <Show when={!props.phone}>
              <footer class="flex min-h-13.75 flex-none flex-wrap items-center justify-between gap-x-3.5 gap-y-2 border-t border-rule px-5 py-2.5 text-muted-foreground">
                <span>{countText(lines()!.length, lost())}</span>
                <Zones lines={lines()!} range={props.range} />
              </footer>
            </Show>
          </div>
        </Show>
        <Show when={props.phone}>
          <PhoneRangeBar range={props.range} onRange={chooseRange}>
            <Show when={lost() && lines()?.length}>
              {(count) => <p class="text-muted-foreground">{countText(count(), true)}</p>}
            </Show>
          </PhoneRangeBar>
        </Show>
      </SplitterPanel>
      <Show when={!props.phone && chosen()}>
        {(line) => (
          <>
            <Show when={panels.beside()}>
              <Divider
                onFocusLost={() => {
                  const line = chosen();
                  if (line) list!.focus(line);
                }}
              />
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
      <Drawer
        open={inSheet()}
        onOpenChange={({ open }) => {
          // It says so again once it has slid out, also when the window got wider and
          // the line is now open beside the list.
          if (!open && inSheet()) close();
        }}
        finalFocusEl={() => {
          if (props.connection.locked()) return loginField();
          // The list is gone when Back went past it.
          const line = lastChosen;
          return line && lines()?.includes(line) ? list!.focusable(line) : null;
        }}
        lazyMount
        unmountOnExit
      >
        <DrawerContent
          showGrabber={false}
          aria-label="Line details"
          class="max-h-[calc(100dvh-4rem)]! rounded-t-[18px]! border-border text-sm shadow-[0_-12px_32px_rgba(27,31,46,.18)]"
        >
          <Show when={sheetLine()}>
            {(line) => (
              <LineDetails
                line={line()}
                showHost={!props.container.host}
                onClose={close}
                phone
              />
            )}
          </Show>
        </DrawerContent>
      </Drawer>
    </SplitterRootProvider>
  );
}

function PhoneHeader(props: { container: Container; onBack: () => void }) {
  return (
    <header class="flex-none border-b border-border bg-background py-1.5 pr-3 pl-1">
      <div class="flex items-center gap-1">
        <a
          href={LIST_ADDRESS}
          aria-label="Back to containers"
          onClick={(event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            event.preventDefault();
            props.onBack();
          }}
          class="flex size-11 flex-none items-center justify-center rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
        >
          <ChevronLeftIcon aria-hidden="true" class="size-4.5" />
        </a>
        <h1 class="min-w-0 flex-1 truncate font-heading text-[18px] leading-normal font-medium">
          {props.container.container}
        </h1>
        <span class="max-w-2/5 truncate text-muted-foreground">
          {props.container.host}
        </span>
      </div>
      <Show when={!props.container.host}>
        <div class="px-2 pb-1">
          <NoHostNote />
        </div>
      </Show>
    </header>
  );
}

/** Between the list and the details beside it. */
function Divider(props: { onFocusLost: () => void }) {
  let divider!: HTMLButtonElement;
  // It goes away when the window gets narrower, and the focus would go with it.
  onCleanup(() => {
    if (document.activeElement === divider) queueMicrotask(() => props.onFocusLost());
  });
  return (
    <SplitterResizeTrigger
      ref={divider}
      id="lines:details"
      aria-label="Resize line details"
      class="group z-2 hover:bg-border focus-visible:ring-0 data-dragging:bg-border"
    >
      <span class="z-1 h-9 w-1.25 flex-none rounded-[3px] bg-grip group-hover:bg-ring group-focus-visible:bg-ring group-data-dragging:bg-ring" />
    </SplitterResizeTrigger>
  );
}

function NoHostNote() {
  return (
    <p class="text-muted-foreground">
      Some lines of this container have no host name, and they can't be read alone. These
      are its lines from every host.
    </p>
  );
}

/** In place of the list, when the hub has no lines to put in it. */
function NoLines(props: { container: string; range: Range; onLatest: () => void }) {
  return (
    <Show
      when={props.range.choice !== "latest"}
      fallback={
        <Message title="No lines" under>
          The hub has no lines from this container.
        </Message>
      }
    >
      <Message
        title="No lines in this range"
        under
        action={
          <Button
            variant="outline"
            onClick={() => props.onLatest()}
            class={cn(pill, "h-8.5 px-3.25 max-md:h-11")}
          >
            Show the latest lines
          </Button>
        }
      >
        Either {props.container} logged nothing between these times, or the lines were
        older than the hub keeps and have been deleted.
      </Message>
    </Show>
  );
}

function countText(count: number, lost: boolean): string {
  const lines = `${count.toLocaleString("en")} ${count === 1 ? "line" : "lines"}`;
  if (lost && count > 0) return `${lines}, loaded before the connection dropped`;
  return count > 1 ? `${lines}, oldest first` : lines;
}

/** The time zone, or two when the clocks changed between the lines. */
function Zones(props: { lines: Line[]; range: Range }) {
  const zones = createMemo(() => {
    const times = props.lines.map((l) => l.time);
    // With no lines, the zone of the time that was asked for.
    if (times.length === 0) {
      times.push(new Date(props.range.start ?? Date.now()).toISOString());
    }
    return [...new Set(times.map(zoneName))];
  });
  return <span>Times are local ({zones().join(", then ")})</span>;
}

/**
 * The list and, while a line is chosen, its details: beside the list with a divider
 * on a wide window, and under it at a fixed height on a narrower one. Neither opening
 * the details nor crossing that width makes the list anew.
 */
function createPanels(open: () => boolean) {
  const beside = createMinWidth(1100);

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
    panels: [
      // Beside the details, the list always has room for the range choices above it.
      { id: "lines", minSize: open() && beside() ? "440px" : undefined },
      ...(open() ? [{ id: "details", ...details() }] : []),
    ],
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
