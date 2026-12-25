import {
  createMemo,
  createSelector,
  createSignal,
  For,
  type JSX,
  onCleanup,
  onMount,
  Show,
} from "solid-js";

import { Button } from "@/components/ui/button/button";
import { cn } from "@/lib/utils";

import type { Line } from "../api";
import { clockTime, dayName, dayOf } from "../time";
import { Failure } from "./message";

/** What LogView asks of the list when something around the lines changes. */
export interface LineListHandle {
  /** Runs a change that adds lines above, and keeps the lines in view in place. */
  addAbove: (change: () => void) => void;
  /** Runs a change that adds lines below, and keeps the lines in view in place. */
  addBelow: (change: () => void) => void;
  /** Runs a change that makes rows taller or shorter, and keeps the reader's place. */
  relayout: (change: () => void) => void;
  /** Notes where the reader has scrolled to, when the browser has not yet said so. */
  noteScroll: () => void;
  /** Runs a change, and goes to the newest line, where the list then stays. */
  toNewest: (change: () => void) => void;
  /** Runs the change that chooses a line, and brings that line into view. */
  show: (line: Line, change: () => void) => void;
  /**
   * Gives a line the keyboard focus, or without a line the list itself. The open line
   * gets it wherever it is. For any other whose time, which shows the focus, is out of
   * view, a line whose time is in view gets it instead, so the list does not move.
   */
  focus: (line?: Line) => void;
  /** The element that `focus` gives a line's focus to, for who moves it themselves. */
  focusable: (line: Line) => HTMLElement;
  /** Whether the keyboard focus is in the list. */
  hasFocus: () => boolean;
  /** The line whose row has the keyboard focus. */
  focusedLine: () => Line | undefined;
}

/** The button below the lines, which brings more of them. */
export interface Below {
  /** Left out once there is nothing more to load. */
  label: string | undefined;
  loadingText: string;
  loading: boolean;
  error: string | undefined;
  onLoad: () => void;
  /** Offers to try again beside the error. */
  retry?: boolean;
  /** Said above the button. */
  note?: JSX.Element;
}

export function LineList(props: {
  ref: (handle: LineListHandle) => void;
  lines: Line[];
  /** The line whose details are open. */
  chosen: Line | undefined;
  onChoose: (line: Line) => void;
  /** Today's local day. */
  today: string;
  wrap: boolean;
  /** Shorter times, no stream column but a tag on stderr lines, and no header. */
  phone: boolean;
  hasOlder?: boolean;
  /** Said beside “Load older lines”. */
  olderNote?: string | undefined;
  loading?: boolean;
  error?: string | undefined;
  onLoadOlder?: () => void;
  /** The reader scrolled up, away from the newest line. */
  onLeave?: () => void;
  /**
   * Where the list opens: at the top, or with this line in the middle. Left out, it
   * opens at the newest line, at the bottom, and only such a list stays there.
   */
  opensAt?: "top" | Line | undefined;
  /** Give the keyboard focus to the line it opens at, unless something else has it. */
  focusOpened?: boolean;
  /** Set for lines of several containers: each is named, with its host when true. */
  named?: { host: boolean } | undefined;
  /** The line that the list was opened for. */
  marked?: Line | undefined;
  /** The list's name for a screen reader. */
  label?: string;
  below?: Below | undefined;
}) {
  let scroller!: HTMLElement;
  let table!: HTMLTableElement;
  let older: HTMLButtonElement | undefined;
  let newer: HTMLButtonElement | undefined;
  const rows = new WeakMap<Line, HTMLTableRowElement>();
  const lineOf = new WeakMap<Element, Line>();

  const topOf = (row: Element) =>
    row.getBoundingClientRect().top - scroller.getBoundingClientRect().top;
  /** How much the rows that stick to the top, the header and the date, cover. */
  const covered = () =>
    (table.tHead?.offsetHeight ?? 0) +
    (table.querySelector<HTMLElement>("[data-day] > th")?.offsetHeight ?? 0);
  const inView = (row: Element) => {
    const top = topOf(row);
    return (
      top + row.getBoundingClientRect().height > covered() && top < scroller.clientHeight
    );
  };

  /** Whether a line's time is in view. It is the line's button, and shows the focus. */
  const timeInView = (row: Element) => {
    const { top, bottom } = row.querySelector("button")!.getBoundingClientRect();
    const start = scroller.getBoundingClientRect().top;
    // Browsers round how far a list is scrolled, so allow a pixel.
    return top - start >= covered() - 1 && bottom - start <= scroller.clientHeight + 1;
  };

  // The reader's place, one of two. A list that opens at the newest line, at the bottom,
  // stays there while it is there. Elsewhere `place` is a row and how far it is
  // below the top of the list: the chosen line when it is in view, or else the first
  // line in view. Rows change height when the window, the panel beside the list, the
  // font or the wrapping changes, and then that row goes back to where it was.
  // eslint-disable-next-line solid/reactivity -- a list is opened once
  const opensAt = props.opensAt;
  const openedLine = typeof opensAt === "object" ? opensAt : undefined;
  const sticks = opensAt === undefined;
  /** The row to put in the middle, until the list has a height to do it with. */
  let opening: HTMLTableRowElement | undefined;
  let atBottom = sticks;
  let place: { row: HTMLTableRowElement; top: number } | undefined;
  let lastTop = 0;
  const isAtBottom = () =>
    scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop < 2;

  /** The first line in view. The rows are in order, so halving finds it. */
  const firstInView = () => {
    const all = table.rows;
    const edge = covered();
    let low = 0;
    let high = all.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      const row = all[middle]!;
      if (topOf(row) + row.getBoundingClientRect().height > edge) high = middle;
      else low = middle + 1;
    }
    while (low < all.length && !lineOf.has(all[low]!)) low++;
    return all[low];
  };
  /**
   * The line that gets the focus, so that the list need not move: the newest at the
   * bottom, or else the first in view. If its time is not in view, the next one's may be.
   */
  const lineToFocus = () => {
    const row = firstInView();
    const first = row && lineOf.get(row);
    const next = first && props.lines[props.lines.indexOf(first) + 1];
    const newest = atBottom ? props.lines.at(-1) : undefined;
    return (
      [newest, first, next].find((line) => line && timeInView(rows.get(line)!)) ?? first
    );
  };
  const notePlace = (line = props.chosen) => {
    const held = line && rows.get(line);
    const row = held && inView(held) ? held : firstInView();
    place = row && { row, top: topOf(row) };
    // Tab goes to a line the reader can see. Leave it alone while a line has it.
    if (!table.contains(document.activeElement)) setTabStop(lineToFocus());
  };

  const focusable = (line: Line) => {
    const out = line !== props.chosen && !timeInView(rows.get(line)!);
    const seen = (out && lineToFocus()) || line;
    setTabStop(seen);
    return rows.get(seen)!.querySelector("button")!;
  };

  /** Scrolls as little as needed to show a whole row, or its start if it is too tall. */
  const reveal = (row: HTMLTableRowElement) => {
    const above = topOf(row) - covered();
    const { height } = row.getBoundingClientRect();
    const below = topOf(row) + height - scroller.clientHeight;
    if (above < 0) scroller.scrollTop += above;
    else if (below > 0) scroller.scrollTop += Math.min(above, below + 8);
  };

  /** Goes back to the reader's place after the layout changed. */
  const settle = () => {
    if (opening) {
      if (!scroller.clientHeight) return;
      const { height } = opening.getBoundingClientRect();
      const middle = (scroller.clientHeight - height) / 2;
      scroller.scrollTop += topOf(opening) - Math.max(covered(), middle);
      place = { row: opening, top: topOf(opening) };
      opening = undefined;
      lastTop = scroller.scrollTop;
      return;
    }
    const chosen = props.chosen && rows.get(props.chosen);
    const held = chosen && place?.row === chosen;
    if (atBottom && !held) scroller.scrollTop = scroller.scrollHeight;
    else if (place?.row.isConnected) scroller.scrollTop += topOf(place.row) - place.top;
    if (held) {
      // One too tall to fit may have been scrolled on purpose.
      const tall =
        chosen.getBoundingClientRect().height > scroller.clientHeight - covered();
      if (!tall || !inView(chosen)) reveal(chosen);
      atBottom = sticks && isAtBottom();
    }
    lastTop = scroller.scrollTop;
  };

  const noteScroll = () => {
    // A list that was replaced can still report a scroll. Its lines have no rows here.
    if (!scroller.isConnected) return;
    const top = scroller.scrollTop;
    // Only a move up means the reader left the bottom: when the list grows, a scroll
    // that is reported late also finds itself above it, without having moved up.
    if (isAtBottom()) atBottom = sticks;
    else if (top < lastTop) {
      if (atBottom) props.onLeave?.();
      atBottom = false;
    }
    lastTop = top;
    notePlace();
  };

  /** Runs a change of the rows and goes back to the reader's place. */
  const changeRows = (change: () => void) => {
    const focused = scroller.contains(document.activeElement);
    change();
    settle();
    // The line with the focus may be gone, or the one that Tab goes to.
    if (focused && !scroller.contains(document.activeElement)) {
      scroller.focus({ preventScroll: true });
    }
    const stop = tabStop();
    if (stop && !rows.get(stop)?.isConnected) setTabStop(lineToFocus());
  };

  /** After a load: its button may be disabled, or gone, and have lost the focus. */
  const giveFocusBack = (button: () => HTMLElement | undefined) => {
    // Unless the owner has moved on.
    if (document.activeElement === document.body) {
      (button() ?? scroller).focus({ preventScroll: true });
    }
  };

  onMount(() => {
    const sizes = new ResizeObserver(settle);
    sizes.observe(scroller);
    sizes.observe(table);
    onCleanup(() => sizes.disconnect());
    const opened = openedLine && rows.get(openedLine);
    if (opened) {
      opening = opened;
      const free = !document.activeElement || document.activeElement === document.body;
      if (props.focusOpened && free) {
        opened.querySelector("button")!.focus({ preventScroll: true });
      }
      settle();
    }
    props.ref({
      addAbove(change) {
        const below = scroller.scrollHeight - scroller.scrollTop;
        change();
        scroller.scrollTop = scroller.scrollHeight - below;
        lastTop = scroller.scrollTop;
        notePlace();
        // eslint-disable-next-line solid/reactivity -- run at once, after a load
        giveFocusBack(() => (props.hasOlder ? older : undefined));
      },
      addBelow(change) {
        notePlace();
        changeRows(change);
        // eslint-disable-next-line solid/reactivity -- run at once, after a load
        giveFocusBack(() => (props.below?.label ? newer : undefined));
      },
      relayout(change) {
        notePlace();
        changeRows(change);
      },
      noteScroll,
      toNewest(change) {
        atBottom = sticks;
        changeRows(change);
      },
      show(line, change) {
        notePlace(line);
        change();
        settle();
        reveal(rows.get(line)!);
        atBottom = sticks && isAtBottom();
        lastTop = scroller.scrollTop;
        notePlace(line);
      },
      focus: (line) => (line ? focusable(line) : scroller).focus({ preventScroll: true }),
      focusable,
      hasFocus: () => scroller.contains(document.activeElement),
      focusedLine() {
        const row = document.activeElement?.closest("[data-line]");
        return row ? lineOf.get(row) : undefined;
      },
    });
  });

  /**
   * Shows the line that the keyboard gave the focus to, if its time is still out of
   * view: the chosen one, or one too tall to fit. A mouse click never scrolls.
   */
  const onFocusIn = ({ target }: FocusEvent) => {
    const row = (target as Element).closest<HTMLTableRowElement>("[data-line]");
    if (row && (target as Element).matches(":focus-visible") && !timeInView(row)) {
      reveal(row);
    }
  };

  // The lines are one stop for Tab, not hundreds. The arrow keys do the rest.
  const [tabStop, setTabStop] = createSignal(openedLine);
  const isTabStop = createSelector(
    () => props.chosen ?? tabStop() ?? props.lines.at(sticks ? -1 : 0),
  );
  const isChosen = createSelector(() => props.chosen);

  /** The first line of each day, when any line is from a day other than today. */
  const days = createMemo(() => {
    const starts = new Set<Line>();
    let day = "";
    let other = false;
    for (const line of props.lines) {
      const its = dayOf(line.time);
      if (its !== day) starts.add(line);
      if (its !== props.today) other = true;
      day = its;
    }
    return other ? starts : new Set<Line>();
  });
  const startsDay = (line: Line) => days().has(line);
  const columns = () => (props.phone ? 2 : props.named ? 4 : 3);

  let pressed = { x: 0, y: 0 };
  const onClick = (line: Line, event: MouseEvent) => {
    // The second click of a double click selects a word, and `detail` is 0 for a key.
    if (event.detail > 1) return;
    // Dragging selects text. A plain click on selected text still counts as a click: the
    // browser clears the selection only after it.
    const moved = Math.hypot(event.clientX - pressed.x, event.clientY - pressed.y) > 3;
    const selecting = moved || event.shiftKey;
    if (event.detail === 1 && selecting && !document.getSelection()?.isCollapsed) return;
    props.onChoose(line);
  };

  return (
    <section
      ref={scroller}
      // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- arrow keys scroll it
      tabindex="0"
      aria-label={props.label ?? "Lines"}
      onScroll={noteScroll}
      onFocusIn={onFocusIn}
      class="relative min-h-0 flex-1 overflow-auto outline-none [overflow-anchor:none] focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
    >
      <table
        ref={table}
        class={cn(
          "w-full table-fixed border-separate border-spacing-0 text-left [font-variant-ligatures:none]",
          props.phone ? "text-[12px]" : props.named ? "min-w-170" : "min-w-140",
        )}
      >
        <Show
          when={!props.phone}
          fallback={
            <colgroup>
              <col class="w-20" />
              <col />
            </colgroup>
          }
        >
          <thead>
            <tr class="*:sticky *:top-0 *:z-2 *:border-b *:border-rule *:bg-table-head *:px-3 *:py-2 *:font-normal *:text-muted-foreground">
              <th scope="col" class="w-35">
                Time
              </th>
              <th scope="col" class="w-24">
                Stream
              </th>
              <Show when={props.named}>
                <th scope="col" class="w-36">
                  Container
                </th>
              </Show>
              <th scope="col">Line</th>
            </tr>
          </thead>
        </Show>
        <Show when={props.hasOlder}>
          <tbody>
            <tr>
              <td colspan={columns()} class="px-3 pt-3 pb-1 text-center">
                <Show when={props.olderNote}>
                  <p role="status" class="mb-2 text-muted-foreground">
                    {props.olderNote}
                  </p>
                </Show>
                <Button
                  ref={older}
                  variant="outline"
                  loading={props.loading}
                  keepFocus
                  loadingText="Loading older lines"
                  class={props.phone ? "h-11 px-4" : undefined}
                  onClick={() => props.onLoadOlder?.()}
                >
                  Load older lines
                </Button>
                <Show when={props.error}>
                  {(error) => (
                    <div class="mt-3 text-left">
                      <Failure>Older lines did not load. {error()}</Failure>
                    </div>
                  )}
                </Show>
              </td>
            </tr>
          </tbody>
        </Show>
        <tbody
          class={
            props.phone
              ? "[&>tr:first-child>td]:pt-2.5 [&>tr:last-child>td]:pb-3"
              : "[&>tr:first-child>td]:pt-2 [&>tr:last-child>td]:pb-2"
          }
        >
          <For each={props.lines}>
            {(line) => (
              <>
                <Show when={startsDay(line)}>
                  <tr data-day>
                    {/* It sticks right below the header, whose height this is. */}
                    <th
                      scope="rowgroup"
                      colspan={columns()}
                      class={cn(
                        "sticky z-1 border-b border-rule bg-background px-3 py-1.5 font-medium",
                        props.phone ? "top-0" : "top-[calc(1lh+1rem+1px)]",
                      )}
                    >
                      {dayName(line.time)}
                    </th>
                  </tr>
                </Show>
                <LineRow
                  ref={(row) => {
                    rows.set(line, row);
                    lineOf.set(row, line);
                  }}
                  line={line}
                  wrap={props.wrap || props.phone}
                  phone={props.phone}
                  chosen={isChosen(line)}
                  named={props.named}
                  marked={line === props.marked}
                  tabStop={isTabStop(line)}
                  onPress={(event) => (pressed = { x: event.clientX, y: event.clientY })}
                  onClick={(event) => onClick(line, event)}
                />
              </>
            )}
          </For>
        </tbody>
        <Show when={props.below}>
          {(below) => (
            <tbody>
              <tr>
                <td colspan={columns()} class="px-3 pt-2 pb-3 text-center">
                  <Show when={below().note}>
                    <p class="mb-2 text-muted-foreground">{below().note}</p>
                  </Show>
                  <Show when={below().label}>
                    <Button
                      ref={newer}
                      variant="outline"
                      loading={below().loading}
                      loadingText={below().loadingText}
                      class={props.phone ? "h-11 px-4" : undefined}
                      onClick={() => below().onLoad()}
                    >
                      {below().label}
                    </Button>
                  </Show>
                  <Show when={below().error}>
                    {(error) => (
                      <div class="mt-3 text-left">
                        <Failure onRetry={below().retry ? below().onLoad : undefined}>
                          {error()}
                        </Failure>
                      </div>
                    )}
                  </Show>
                </td>
              </tr>
            </tbody>
          )}
        </Show>
      </table>
    </section>
  );
}

function LineRow(props: {
  ref: (row: HTMLTableRowElement) => void;
  line: Line;
  wrap: boolean;
  phone: boolean;
  chosen: boolean;
  named: { host: boolean } | undefined;
  marked: boolean;
  tabStop: boolean;
  onPress: (event: MouseEvent) => void;
  onClick: (event: MouseEvent) => void;
}) {
  return (
    // The button in it does the same for the keyboard: its click arrives here too.
    // oxlint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/no-noninteractive-element-interactions
    <tr
      ref={(row) => props.ref(row)}
      data-line
      data-chosen={props.chosen ? "" : undefined}
      aria-current={props.marked ? "true" : undefined}
      onMouseDown={(event) => props.onPress(event)}
      onClick={(event) => props.onClick(event)}
      class={cn(
        "cursor-pointer *:align-top",
        props.phone ? "h-7 *:py-1 *:first:pl-3 *:last:pr-3" : "*:px-3 *:py-0.5",
        props.chosen ? "*:bg-chosen" : props.marked ? "*:bg-brand/12" : "hover:*:bg-page",
        // A red bar at the row's left edge.
        props.line.error && "*:first:shadow-[inset_3px_0_0_var(--destructive)]",
      )}
    >
      <td class="text-muted-foreground">
        <button
          type="button"
          tabindex={props.tabStop ? 0 : -1}
          aria-expanded={props.chosen}
          title={props.line.time}
          class="cursor-pointer rounded-[3px] outline-none select-text hover:text-brand hover:underline focus-visible:ring-2 focus-visible:ring-ring"
        >
          {clockTime(props.line.time).slice(0, props.phone ? 8 : undefined)}
        </button>
      </td>
      <Show when={!props.phone}>
        <td>
          <span
            class={cn(
              "-ml-1.25 rounded-[5px] px-1.25 py-px",
              props.line.stream === "stderr" ? "bg-tag" : "text-muted-foreground",
            )}
          >
            {props.line.stream}
          </span>
        </td>
      </Show>
      <Show when={!props.phone && props.named}>
        {(named) => (
          <td class="wrap-anywhere">
            {props.line.container}
            <Show when={named().host}>
              <span class="block text-muted-foreground">{props.line.host}</span>
            </Show>
          </td>
        )}
      </Show>
      {/* Log text is untrusted. Solid writes it as text, never as HTML. */}
      <td
        class={
          props.wrap
            ? "wrap-anywhere whitespace-pre-wrap"
            : "overflow-hidden text-ellipsis whitespace-pre"
        }
      >
        <Show when={props.phone && props.named}>
          {(named) => (
            <span class="block truncate text-muted-foreground">
              {props.line.container}
              <Show when={named().host && props.line.host}> · {props.line.host}</Show>
            </span>
          )}
        </Show>
        {/* Not selected with the text, so copying a line gives the line alone. */}
        <Show when={props.line.error}>
          <span class="mr-1.5 rounded-[4px] bg-destructive-subtle px-1 text-wrong select-none">
            error
          </span>
        </Show>
        <Show when={props.phone && props.line.stream === "stderr"}>
          <span class="mr-1.5 rounded-[4px] bg-tag px-1">stderr</span>
        </Show>
        {props.line.text}
      </td>
    </tr>
  );
}
