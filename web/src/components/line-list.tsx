import {
  createMemo,
  createSelector,
  createSignal,
  For,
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
  /** Runs a change that makes rows taller or shorter, and keeps the reader's place. */
  relayout: (change: () => void) => void;
  /** Notes where the reader has scrolled to, when the browser has not yet said so. */
  noteScroll: () => void;
  /** Runs a change, and goes to the newest line, where the list then stays. */
  toNewest: (change: () => void) => void;
  /** Runs the change that chooses a line, and brings that line into view. */
  show: (line: Line, change: () => void) => void;
  /**
   * Gives a line the keyboard focus. When its time, which shows the focus, is out of
   * view, a line whose time is in view gets it instead, so the list does not move.
   */
  focus: (line: Line) => void;
  /** The element that `focus` gives the focus to, for who moves it themselves. */
  focusable: (line: Line) => HTMLElement;
  /** Whether the keyboard focus is in the list. */
  hasFocus: () => boolean;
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
  /** Shorter times, a label on stderr lines only, and no header. */
  phone: boolean;
  hasOlder: boolean;
  loading: boolean;
  error: string | undefined;
  onLoadOlder: () => void;
  /** The reader scrolled up, away from the newest line. */
  onLeave: () => void;
}) {
  let scroller!: HTMLElement;
  let table!: HTMLTableElement;
  let older: HTMLButtonElement | undefined;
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

  // The reader's place, one of two. The list opens at the newest line, at the bottom,
  // and while it is there it stays there. Elsewhere `place` is a row and how far it is
  // below the top of the list: the chosen line when it is in view, or else the first
  // line in view. Rows change height when the window, the panel beside the list, the
  // font or the wrapping changes, and then that row goes back to where it was.
  let atBottom = true;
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
    const seen = (!timeInView(rows.get(line)!) && lineToFocus()) || line;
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
    const chosen = props.chosen && rows.get(props.chosen);
    const held = chosen && place?.row === chosen;
    if (atBottom && !held) scroller.scrollTop = scroller.scrollHeight;
    else if (place?.row.isConnected) scroller.scrollTop += topOf(place.row) - place.top;
    if (held) {
      // One too tall to fit may have been scrolled on purpose.
      const tall =
        chosen.getBoundingClientRect().height > scroller.clientHeight - covered();
      if (!tall || !inView(chosen)) reveal(chosen);
      atBottom = isAtBottom();
    }
    lastTop = scroller.scrollTop;
  };

  const noteScroll = () => {
    const top = scroller.scrollTop;
    // Only a move up means the reader left the bottom: when the list grows, a scroll
    // that is reported late also finds itself above it, without having moved up.
    if (isAtBottom()) atBottom = true;
    else if (top < lastTop) {
      if (atBottom) props.onLeave();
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

  onMount(() => {
    const sizes = new ResizeObserver(settle);
    sizes.observe(scroller);
    sizes.observe(table);
    onCleanup(() => sizes.disconnect());
    props.ref({
      addAbove(change) {
        const below = scroller.scrollHeight - scroller.scrollTop;
        change();
        scroller.scrollTop = scroller.scrollHeight - below;
        lastTop = scroller.scrollTop;
        notePlace();
        // The button was disabled while it loaded, or is gone now, so it lost the
        // keyboard focus. Give it back, unless the owner has moved on.
        if (document.activeElement === document.body) {
          (props.hasOlder ? older : scroller)?.focus({ preventScroll: true });
        }
      },
      relayout(change) {
        notePlace();
        changeRows(change);
      },
      noteScroll,
      toNewest(change) {
        atBottom = true;
        changeRows(change);
      },
      show(line, change) {
        notePlace(line);
        change();
        settle();
        reveal(rows.get(line)!);
        atBottom = isAtBottom();
        lastTop = scroller.scrollTop;
        notePlace(line);
      },
      focus: (line) => focusable(line).focus({ preventScroll: true }),
      focusable,
      hasFocus: () => scroller.contains(document.activeElement),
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
  const [tabStop, setTabStop] = createSignal<Line>();
  const isTabStop = createSelector(() => props.chosen ?? tabStop() ?? props.lines.at(-1));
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
  const columns = () => (props.phone ? 2 : 3);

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
      aria-label="Lines"
      onScroll={noteScroll}
      onFocusIn={onFocusIn}
      class="relative min-h-0 flex-1 overflow-auto outline-none [overflow-anchor:none] focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
    >
      <table
        ref={table}
        class={cn(
          "w-full table-fixed border-separate border-spacing-0 text-left [font-variant-ligatures:none]",
          props.phone ? "text-[12px]" : "min-w-140",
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
              <th scope="col">Line</th>
            </tr>
          </thead>
        </Show>
        <Show when={props.hasOlder}>
          <tbody>
            <tr>
              <td colspan={columns()} class="px-3 pt-3 pb-1 text-center">
                <Button
                  ref={older}
                  variant="outline"
                  loading={props.loading}
                  loadingText="Loading older lines"
                  class={props.phone ? "h-11 px-4" : undefined}
                  onClick={() => props.onLoadOlder()}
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
                  tabStop={isTabStop(line)}
                  onPress={(event) => (pressed = { x: event.clientX, y: event.clientY })}
                  onClick={(event) => onClick(line, event)}
                />
              </>
            )}
          </For>
        </tbody>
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
      onMouseDown={(event) => props.onPress(event)}
      onClick={(event) => props.onClick(event)}
      class={cn(
        "cursor-pointer *:align-top",
        props.phone ? "h-7 *:py-1 *:first:pl-3 *:last:pr-3" : "*:px-3 *:py-0.5",
        props.chosen ? "*:bg-chosen" : "hover:*:bg-page",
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
      {/* Log text is untrusted. Solid writes it as text, never as HTML. */}
      <td
        class={
          props.wrap
            ? "wrap-anywhere whitespace-pre-wrap"
            : "overflow-hidden text-ellipsis whitespace-pre"
        }
      >
        <Show when={props.phone && props.line.stream === "stderr"}>
          <span class="mr-1.5 rounded-[4px] bg-tag px-1">stderr</span>
        </Show>
        {props.line.text}
      </td>
    </tr>
  );
}
