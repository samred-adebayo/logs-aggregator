import ChevronLeftIcon from "lucide-solid/icons/chevron-left";
import XIcon from "lucide-solid/icons/x";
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
import { cn } from "@/lib/utils";

import { LIST_ADDRESS } from "../address";
import {
  type Around,
  type Container,
  getLinesAround,
  getNewerLines,
  getNewestLines,
  type Line,
  type News,
  type Page,
} from "../api";
import type { Connection } from "../connection";
import { addLines, compare, follow, has, KEEP } from "../live";
import {
  createToday,
  cursorTime,
  LATEST,
  momentText,
  type Range,
  withErrors,
  zoneName,
} from "../time";
import { ConnectionBanner } from "./connection-banner";
import { LineList, type LineListHandle } from "./line-list";
import { LinePanels, type LinePanelsHandle } from "./line-panels";
import { type LiveState, LiveSwitch, NewLines } from "./live-switch";
import { Failure, Message, pill } from "./message";
import { PhoneRangeBar, RangeBar } from "./range-bar";

/** How long new lines are collected before they are drawn together, in milliseconds. */
const DRAW_EVERY = 150;
/** How long a tab out of sight stays connected. */
const HIDDEN_FOR = 60_000;
/** How long the first answer may take before the switch says that it is not there. */
const PATIENCE = 500;

const RELOADED = {
  restart: "The hub was restarted. These are its newest lines.",
  missed: "Too many lines arrived meanwhile to add them all. These are the newest.",
};

/**
 * Whether one place in a container's lines is before another, each `<time>.<id>`. As
 * numbers, the nanoseconds of the times would be rounded.
 */
function isBefore(place: string, than: string): boolean {
  const [time, id] = place.split(".").map(BigInt);
  const [thanTime, thanId] = than.split(".").map(BigInt);
  return time === thanTime ? id! < thanId! : time! < thanTime!;
}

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
  /** Whether new lines are to show by themselves. */
  live: boolean;
  onLive: (live: boolean) => void;
  connection: Connection;
  /** The whole screen of a phone: the range at the bottom, the details in a sheet. */
  phone: boolean;
  /** The address of the search that this is a result of, when it was reached so. */
  results?: string | undefined;
  /** Returns to those results, or to the container list. */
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
  // For the lines around one: where the list opens, and whether that is the line itself.
  const [opened, setOpened] = createSignal<{ line: Line; found: boolean }>();
  /** Where the next newer page starts, when the list does not reach the newest line. */
  const [newer, setNewer] = createSignal<string | null>(null);
  const [loadingNewer, setLoadingNewer] = createSignal(false);
  const [newerError, setNewerError] = createSignal<string>();
  let list: LineListHandle | undefined;

  let wanted = new AbortController();
  onCleanup(() => wanted.abort());

  // Following. `position` is up to where the hub's lines are on the screen, and `heard`
  // up to where the page has them at all. The stream goes on from `heard`.
  let position = "";
  let heard = "";
  let stream: AbortController | undefined;
  const [connected, setConnected] = createSignal(false);
  /** Not connected, and for longer than it takes to connect. */
  const [late, setLate] = createSignal(false);
  /** The reader scrolled up or opened a line, so the list stands still. */
  const [paused, setPaused] = createSignal(false);
  /** Arrived, and not drawn yet. */
  let incoming: Line[] = [];
  /** Arrived while the list is paused: the newest of them, and how many in all. */
  let held: Line[] = [];
  const [arrived, setArrived] = createSignal(0);
  /** The hub can't say what came after the lines shown, so they can't be added to. */
  const [gap, setGap] = createSignal<keyof typeof RELOADED>();
  /** Why the newest lines are to be loaded again, while they are. */
  let again: keyof typeof RELOADED | undefined;
  const [notice, setNotice] = createSignal<string>();
  /** Older than the list, and stored while a page of older lines was on its way. */
  let below: Line[] = [];
  let drawing: ReturnType<typeof setTimeout> | undefined;
  let patience: ReturnType<typeof setTimeout> | undefined;
  let switchButton: HTMLButtonElement | undefined;

  const forgetNew = () => {
    clearTimeout(drawing);
    drawing = undefined;
    incoming = [];
    held = [];
    batch(() => {
      setPaused(false);
      setArrived(0);
      setGap(undefined);
    });
  };
  const stopStream = () => {
    stream?.abort();
    stream = undefined;
    setConnected(false);
  };
  onCleanup(() => {
    stopStream();
    clearTimeout(drawing);
    clearTimeout(patience);
  });

  const dropLines = () => {
    list = undefined;
    forgetNew();
    setChosen(undefined);
    setLines(undefined);
    setStale(false);
    forgetAround();
    setLoaded((n) => n + 1);
  };
  const forgetAround = () => {
    setOpened(undefined);
    setNewer(null);
    setNewerError(undefined);
  };

  /**
   * Runs a change that may take away what has the keyboard focus: new lines, or none, in
   * place of those shown. The focus then goes to the same line in the new list, or else
   * to the list, or without a list to the live switch.
   */
  const keepingFocus = (change: () => void) => {
    const held = document.activeElement;
    const line = list?.focusedLine();
    change();
    if (held?.isConnected || document.activeElement !== document.body) return;
    if (!list) {
      switchButton?.focus({ preventScroll: true });
      return;
    }
    // A new list still stands at its top.
    list.toNewest(() => {});
    list.focus(line && lines()!.find((other) => other.cursor === line.cursor));
  };

  /** Reads the newest page first, and after that the page before the oldest line. */
  const load = async () => {
    if (loading()) return;
    const { signal } = wanted;
    const first = again !== undefined || stale() || !lines();
    // Asked for again as they are now, however long the hub is away.
    const { container, range } = props;
    const cursor = first ? null : next();
    below = [];
    batch(() => {
      setLoading(true);
      setError(undefined);
    });
    try {
      const page = await props.connection.run(
        (): Promise<Page | Around> =>
          first && range.choice === "around"
            ? getLinesAround(container, range.at!, signal)
            : getNewestLines(container, range, cursor, signal),
        signal,
      );
      if (signal.aborted) return;
      if (again && paused()) {
        // The reader began to read meanwhile. Wait until they ask for the newest lines.
        const why = again;
        again = undefined;
        heard = page.position;
        batch(() => {
          setGap(why);
          setLoading(false);
        });
        startStream();
        return;
      }
      const show = () =>
        batch(() => {
          if (first) {
            dropLines();
            // Lines around one are not the newest, so nothing can follow on from them.
            position = heard = range.choice === "around" ? "" : page.position;
            if ("newer" in page) {
              const { near } = page;
              setOpened(near && { line: near, found: near.cursor === range.at });
              setNewer(page.newer);
            }
            setNotice(again && RELOADED[again]);
            again = undefined;
          }
          const older = page.lines.toReversed();
          const all = [...older, ...(lines() ?? [])];
          // The hub read the page before it stored these. Those that are older still
          // come with the next page.
          // An errors-only page can reach back further than its oldest line: to `next`.
          const missing = below.filter(
            (line) =>
              page.next === null ||
              (range.onlyErrors
                ? !isBefore(line.cursor, page.next)
                : older[0] && compare(older[0], line) < 0),
          );
          below = [];
          setLines(missing.length > 0 ? addLines(all, missing) : all);
          setImage((shown) => lines()!.at(-1)?.image || shown);
          setNext(page.next);
          setLoading(false);
        });
      if (first || !list) keepingFocus(show);
      else list.addAbove(show);
      if (first) startStream();
    } catch (e) {
      if (signal.aborted) return;
      again = undefined;
      keepingFocus(() =>
        batch(() => {
          if (first) dropLines();
          setError((e as Error).message);
          setLoading(false);
        }),
      );
    }
  };

  /** Reads the page after the newest line, for a list that opened around a line. */
  const loadNewer = async () => {
    const cursor = newer();
    if (loadingNewer() || cursor === null) return;
    const { signal } = wanted;
    const { container } = props;
    batch(() => {
      setLoadingNewer(true);
      setNewerError(undefined);
    });
    try {
      const page = await props.connection.run(
        () => getNewerLines(container, cursor, signal),
        signal,
      );
      if (signal.aborted) return;
      // eslint-disable-next-line solid/reactivity -- run at once, after a load
      list!.addBelow(() =>
        batch(() => {
          // Oldest first, as the list is.
          setLines([...lines()!, ...page.lines]);
          setNewer(page.next);
          setLoadingNewer(false);
        }),
      );
    } catch (e) {
      if (signal.aborted) return;
      // eslint-disable-next-line solid/reactivity -- run at once, after a load
      list!.addBelow(() =>
        batch(() => {
          setNewerError((e as Error).message);
          setLoadingNewer(false);
        }),
      );
    }
  };

  /** Cancels what is being loaded. */
  const cancelLoad = () => {
    wanted.abort();
    wanted = new AbortController();
    setLoading(false);
    setLoadingNewer(false);
  };
  /** Loads the newest lines again, in place of those shown, which stay until then. */
  const reload = (why: keyof typeof RELOADED) => {
    stopStream();
    cancelLoad();
    forgetNew();
    again = why;
    void load();
  };

  /** Puts new lines in the list, and drops the oldest when it gets too long. */
  const show = (added: Line[], goTo: "relayout" | "toNewest") => {
    const change = () =>
      batch(() => {
        if (goTo === "toNewest") setChosen(undefined);
        if (added.length === 0) return;
        const all = addLines(lines()!, added);
        // Not while older lines are on their way: they would no longer fit on top.
        const extra = loading() ? 0 : Math.max(0, all.length - KEEP);
        if (extra > 0) setNext(all[extra]!.cursor);
        setLines(extra > 0 ? all.slice(extra) : all);
        setImage((shown) => all.at(-1)!.image || shown);
      });
    if (list) list[goTo](change);
    // Without a list there is a message with a button, which the first line replaces.
    else keepingFocus(change);
    position = heard;
  };

  /** Whether a line that arrived belongs in the list, and is not there yet. */
  const belongs = (line: Line) => {
    const { start, onlyErrors } = props.range;
    if (start !== undefined && Date.parse(line.time) < start) return false;
    if (onlyErrors && !line.error) return false;
    const shown = lines()!;
    // What was read reaches back to the oldest line shown. For errors it reaches to
    // `next`, which can be older than that line, or there may be no line at all.
    const edge = next();
    const unread =
      edge !== null &&
      (onlyErrors
        ? isBefore(line.cursor, edge)
        : shown[0] !== undefined && compare(line, shown[0]) < 0);
    if (unread) {
      // “Load older lines” brings it, unless that page has been read already.
      if (loading()) below.push(line);
      return false;
    }
    return !has(shown, line);
  };
  const draw = () => {
    drawing = undefined;
    const added = incoming.filter(belongs);
    incoming = [];
    // Otherwise lines that keep arriving would pull a reader who scrolls up back down.
    list?.noteScroll();
    if (!paused()) {
      show(added, "relayout");
      return;
    }
    setArrived((n) => n + added.length);
    held.push(...added);
    // Only the newest would stay in the list anyway.
    if (held.length > 2 * KEEP) held = held.sort(compare).slice(-KEEP);
  };

  const hear = (news: News) => {
    heard = news.position;
    if (news.kind === "reset") {
      if (!paused()) return reload(news.reason);
      // The reader keeps the lines they are reading until they ask for the newest.
      clearTimeout(drawing);
      drawing = undefined;
      incoming = [];
      held = [];
      setGap(news.reason);
    } else if (news.lines.length > 0 && !gap()) {
      incoming.push(...news.lines);
      drawing ??= setTimeout(draw, DRAW_EVERY);
    } else if (!paused() && drawing === undefined) position = heard;
  };

  let asleep = false;
  const startStream = () => {
    if (!props.live || asleep || stream || !heard || again || stale() || !lines()) return;
    stream = new AbortController();
    void follow({
      container: props.container,
      connection: props.connection,
      after: () => heard,
      hear,
      onConnected: (is) =>
        batch(() => {
          setConnected(is);
          if (!is) setLate(true);
        }),
      signal: stream.signal,
    });
  };
  const bePatient = () => {
    clearTimeout(patience);
    setLate(false);
    patience = setTimeout(() => setLate(true), PATIENCE);
  };

  /** Follows again after a pause, with the lines that arrived during it. */
  const resume = () => {
    const missed = gap();
    if (missed) {
      setChosen(undefined);
      reload(missed);
    } else {
      // A page of older lines would no longer fit on top if the oldest are dropped.
      cancelLoad();
      const added = [...held, ...incoming.filter(belongs)];
      forgetNew();
      show(added, "toNewest");
    }
    // The button that was pressed may be gone.
    switchButton?.focus({ preventScroll: true });
  };

  createEffect(
    on(
      () => props.live,
      (live) => {
        if (live) {
          bePatient();
          if (lines() && !stale()) show([], "toNewest");
          startStream();
        } else {
          stopStream();
          forgetNew();
          setNotice(undefined);
          // What was heard and not shown is asked for again next time.
          heard = position;
        }
      },
      { defer: true },
    ),
  );

  // Browsers open only about six connections to one site. Tabs that nobody looks at
  // would use them up.
  let sleep: ReturnType<typeof setTimeout> | undefined;
  const onVisible = () => {
    clearTimeout(sleep);
    if (document.hidden) {
      sleep = setTimeout(() => {
        asleep = true;
        stopStream();
      }, HIDDEN_FOR);
    } else if (asleep) {
      asleep = false;
      bePatient();
      startStream();
    }
  };
  onMount(onVisible);
  document.addEventListener("visibilitychange", onVisible);
  onCleanup(() => {
    clearTimeout(sleep);
    document.removeEventListener("visibilitychange", onVisible);
  });

  const liveState = (): LiveState => {
    if (!props.live) return "off";
    if (connected()) return paused() ? "paused" : "live";
    return late() || props.connection.lost() ? "lost" : "off";
  };
  const onSwitch = () => {
    if (liveState() === "paused") resume();
    else props.onLive(!props.live);
  };

  createEffect(
    on(
      () => props.range,
      () => {
        stopStream();
        cancelLoad();
        again = undefined;
        bePatient();
        batch(() => {
          forgetNew();
          setNotice(undefined);
          if (lines()?.length) {
            setChosen(undefined);
            setStale(true);
            forgetAround();
          } else dropLines();
          setNext(null);
          setLoading(false);
        });
        void load();
      },
    ),
  );

  const today = createToday();

  const lost = () => props.connection.lost();
  /** Old lines show only once it is clear that the new ones don't come. */
  const showsLines = () => lines() !== undefined && (!stale() || lost());
  const chooseRange = (range: Range) => props.onRange(range);
  /** Whether the lines shown are error lines only. Stale ones are from before. */
  const onlyErrors = () => !stale() && !!props.range.onlyErrors;
  /** How far back the hub has read for errors, when there is more to read. */
  const readTo = () => {
    const edge = next();
    return onlyErrors() && edge !== null ? momentText(cursorTime(edge)) : undefined;
  };
  const footText = () => {
    switch (liveState()) {
      case "live":
        return "Following. New lines appear at the bottom.";
      case "paused":
        return "Paused while you read. The hub is still storing new lines.";
      default:
        return countText(lines()!.length, lost(), onlyErrors());
    }
  };

  let panels!: LinePanelsHandle;

  return (
    <LinePanels
      ref={(handle) => (panels = handle)}
      lines={lines()}
      chosen={chosen()}
      onChosen={setChosen}
      list={() => list}
      onChoosing={() => {
        if (props.live) setPaused(true);
      }}
      connection={props.connection}
      phone={props.phone}
      onSheet={(close) => props.onSheet(close)}
      showHost={!props.container.host}
    >
      <Show
        when={props.phone}
        fallback={
          <>
            <header class="flex flex-none flex-wrap items-center gap-x-4 gap-y-3 px-5 pt-4 pb-3.5">
              <div class="min-w-0 flex-[1_1_200px]">
                <h1 class="truncate font-heading text-[22px] leading-tight font-medium tracking-[-0.02em]">
                  {props.container.container}
                </h1>
                {/* The space keeps the row's height until the image is known. */}
                <div class="truncate text-muted-foreground">{image() || "\u00a0"}</div>
                <Show when={!props.container.host}>
                  <NoHostNote />
                </Show>
              </div>
              <LiveSwitch
                ref={(button) => (switchButton = button)}
                state={liveState()}
                onClick={onSwitch}
              />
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
        <PhoneHeader
          container={props.container}
          results={props.results}
          onBack={() => props.onBack()}
        />
      </Show>
      <ConnectionBanner connection={props.connection} live={props.live} />
      <Show when={notice()}>
        {(text) => <Notice onClose={() => setNotice(undefined)}>{text()}</Notice>}
      </Show>
      <Show when={showsLines() && lines()!.length > 0 && opened()?.found === false}>
        <p
          role="status"
          class="flex-none border-b border-rule bg-table-head px-5 py-2 text-muted-foreground max-md:px-3"
        >
          That line is no longer stored. These are the lines from around its time.
        </p>
      </Show>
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
      {/* Keyed: each range gets a new list, which opens at its newest line, or at
            the line that the range is around. */}
      <Show when={lines() && loaded()} keyed>
        <div hidden={!showsLines()} class="flex min-h-0 flex-1 flex-col">
          <Show
            when={lines()!.length > 0}
            fallback={
              <Show
                when={onlyErrors()}
                fallback={
                  <NoLines
                    container={props.container.container}
                    range={props.range}
                    onLatest={() => chooseRange(LATEST)}
                  />
                }
              >
                <NoErrorLines
                  container={props.container.container}
                  range={props.range}
                  readTo={readTo()}
                  loading={loading()}
                  error={error()}
                  onOlder={() => void load()}
                  onAll={() => chooseRange(withErrors(props.range, false))}
                />
              </Show>
            }
          >
            <LineList
              ref={(handle) => (list = handle)}
              lines={lines()!}
              chosen={chosen()}
              onChoose={(line) => panels.toggle(line)}
              today={today()}
              wrap={props.wrap}
              phone={props.phone}
              hasOlder={next() !== null}
              olderNote={readTo() && `Read back to ${readTo()}.`}
              loading={loading()}
              error={error()}
              onLoadOlder={load}
              onLeave={() => {
                if (props.live) setPaused(true);
              }}
              opensAt={opened()?.line}
              focusOpened={opened()?.found === true && !props.connection.locked()}
              marked={opened()?.found ? opened()!.line : undefined}
              below={
                newer() === null
                  ? undefined
                  : {
                      label: "Load newer lines",
                      loadingText: "Loading newer lines",
                      loading: loadingNewer(),
                      error: newerError() && `Newer lines did not load. ${newerError()}`,
                      onLoad: () => void loadNewer(),
                    }
              }
            />
          </Show>
          <Show when={props.live && paused() && (arrived() > 0 || gap())}>
            <NewLines count={gap() ? undefined : arrived()} onClick={resume} />
          </Show>
          <Show when={!props.phone}>
            <footer class="flex min-h-13.75 flex-none flex-wrap items-center justify-between gap-x-3.5 gap-y-2 border-t border-rule px-5 py-2.5 text-muted-foreground">
              <span>{footText()}</span>
              <Zones lines={lines()!} range={props.range} />
            </footer>
          </Show>
        </div>
      </Show>
      <Show when={props.phone}>
        <PhoneRangeBar
          range={props.range}
          onRange={chooseRange}
          beside={
            <LiveSwitch
              ref={(button) => (switchButton = button)}
              state={liveState()}
              onClick={onSwitch}
              phone
            />
          }
        >
          <Show when={lost() && lines()?.length}>
            {(count) => (
              <p class="text-muted-foreground">
                {countText(count(), true, onlyErrors())}
              </p>
            )}
          </Show>
        </PhoneRangeBar>
      </Show>
    </LinePanels>
  );
}

/** Says once what the page did by itself. */
function Notice(props: { children: string; onClose: () => void }) {
  return (
    <div class="flex flex-none items-center gap-3 border-b border-rule bg-table-head py-1 pr-3 pl-5 text-muted-foreground max-md:pr-1 max-md:pl-3">
      <p role="status" class="min-w-0 flex-1 py-1">
        {props.children}
      </p>
      <Button
        variant="ghost"
        aria-label="Close this message"
        onClick={() => props.onClose()}
        class="size-8 flex-none rounded-lg p-0 hover:bg-rule max-md:size-11"
      >
        <XIcon aria-hidden="true" class="size-4" />
      </Button>
    </div>
  );
}

function PhoneHeader(props: {
  container: Container;
  results: string | undefined;
  onBack: () => void;
}) {
  return (
    <header class="flex-none border-b border-border bg-background py-1.5 pr-3 pl-1">
      <div class="flex items-center gap-1">
        <a
          href={props.results ?? LIST_ADDRESS}
          aria-label={props.results ? "Back to results" : "Back to containers"}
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
      when={props.range.choice !== "latest" && props.range.choice !== "around"}
      fallback={
        <Show
          when={props.range.choice === "around"}
          fallback={
            <Message title="No lines" under>
              The hub has no lines from this container.
            </Message>
          }
        >
          <Message
            title="No lines around this one"
            under
            action={<ShowLatest onClick={() => props.onLatest()} />}
          >
            The line, and those around it, are no longer stored.
          </Message>
        </Show>
      }
    >
      <Message
        title="No lines in this range"
        under
        action={<ShowLatest onClick={() => props.onLatest()} />}
      >
        Either {props.container} logged nothing between these times, or the lines were
        older than the hub keeps and have been deleted.
      </Message>
    </Show>
  );
}

/**
 * In place of the list, when there are no error lines to put in it. While the hub has
 * more to read, that is not to say that there are none.
 */
function NoErrorLines(props: {
  container: string;
  range: Range;
  /** How far back the hub has read, or undefined once it has read it all. */
  readTo: string | undefined;
  loading: boolean;
  error: string | undefined;
  onOlder: () => void;
  onAll: () => void;
}) {
  const ranged = () => props.range.choice !== "latest";
  return (
    <Show
      when={props.readTo}
      fallback={
        <Message
          title={ranged() ? "No error lines in this range" : "No error lines"}
          under
          action={
            <Button
              variant="outline"
              onClick={() => props.onAll()}
              class={cn(pill, "h-8.5 px-3.25 max-md:h-11")}
            >
              Show all lines
            </Button>
          }
        >
          {ranged()
            ? `Either ${props.container} logged no errors between these times, or the lines were older than the hub keeps and have been deleted.`
            : "The hub has no error lines from this container."}
        </Message>
      }
    >
      <Message
        title={`No error lines yet, back to ${props.readTo}.`}
        under
        action={
          <>
            <Button
              variant="outline"
              loading={props.loading}
              keepFocus
              loadingText="Loading older lines"
              onClick={() => props.onOlder()}
              class={cn(pill, "h-8.5 px-3.25 max-md:h-11")}
            >
              Load older lines
            </Button>
            <Show when={props.error}>
              {(error) => <Failure>Older lines did not load. {error()}</Failure>}
            </Show>
          </>
        }
      >
        The hub has not read further back than this. It goes on when you ask.
      </Message>
    </Show>
  );
}

function ShowLatest(props: { onClick: () => void }) {
  return (
    <Button
      variant="outline"
      onClick={() => props.onClick()}
      class={cn(pill, "h-8.5 px-3.25 max-md:h-11")}
    >
      Show the latest lines
    </Button>
  );
}

function countText(count: number, lost: boolean, errors: boolean): string {
  const kind = errors ? "error " : "";
  const lines = `${count.toLocaleString("en")} ${kind}${count === 1 ? "line" : "lines"}`;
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
