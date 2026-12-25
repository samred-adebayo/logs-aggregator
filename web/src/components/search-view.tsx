import ChevronLeftIcon from "lucide-solid/icons/chevron-left";
import {
  createEffect,
  createMemo,
  createSignal,
  createUniqueId,
  For,
  on,
  onCleanup,
  Show,
} from "solid-js";

import { Input } from "@/components/ui/input/input";
import { cn } from "@/lib/utils";

import { addressOf, LIST_ADDRESS, type Search, sameContainer } from "../address";
import type { Container, Line } from "../api";
import type { Connection } from "../connection";
import type { Results } from "../search";
import {
  createToday,
  cursorTime,
  momentText,
  type Range,
  rangeFor,
  rangeQuery,
  withErrors,
} from "../time";
import { ConnectionBanner } from "./connection-banner";
import { LineList, type LineListHandle } from "./line-list";
import { LinePanels, type LinePanelsHandle } from "./line-panels";
import { Failure, Message } from "./message";
import { PhoneRangeBar, RangeBar } from "./range-bar";
import { byHost } from "./sidebar";

/** How long the typing has to stop before the hub is asked, in milliseconds. */
const PAUSE = 400;

/**
 * The search: what to look for and where, and the lines that match, newest first. The
 * results are held by `search.ts`, so they are still there after a visit to one of
 * their containers.
 */
export function SearchView(props: {
  results: Results;
  search: Search;
  range: Range;
  containers: Container[] | undefined;
  /** Changes what is searched for, in the address. */
  onSearch: (search: Search, range: Range) => void;
  /** Goes to a result's container, at that result. */
  onResult: (line: Line) => void;
  wrap: boolean;
  onWrap: (wrap: boolean) => void;
  connection: Connection;
  phone: boolean;
  /** Returns to the container list. */
  onBack: () => void;
  onSheet: (close: (() => void) | undefined) => void;
  /** Whether the reader just opened the search, so the field is to take the focus. */
  toField: boolean;
  onFocused: () => void;
}) {
  let field!: HTMLInputElement;
  let box!: HTMLDivElement;
  let list: LineListHandle | undefined;
  let panels!: LinePanelsHandle;
  const results = () => props.results.lines();

  createEffect(() => {
    if (!props.toField) return;
    field.focus();
    props.onFocused();
  });

  let pause: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(pause));
  // The field follows the address, such as on Back. While typing it is ahead of it.
  const text = createMemo(() => props.search.text);
  createEffect(
    on(text, (to) => {
      if (field.value === to) return;
      clearTimeout(pause);
      field.value = to;
    }),
  );
  /** Searches for what is in the field, here or where it says. */
  const change = (where = props.search.where, range = props.range) => {
    clearTimeout(pause);
    props.onSearch({ text: field.value, where }, range);
  };
  /** Enter asks again, also for the same search, with a preset counted from now. */
  const enter = (event: SubmitEvent) => {
    event.preventDefault();
    const { choice } = props.range;
    const range =
      choice === "15m" || choice === "1h" || choice === "24h"
        ? withErrors(rangeFor(choice), props.range.onlyErrors)
        : props.range;
    props.results.ask({ text: field.value, where: props.search.where }, range, true);
    change(props.search.where, range);
    // It closes the keyboard, which covers half of a phone's screen.
    if (props.phone && field.value) box.focus({ preventScroll: true });
  };
  const onKeyDown = (event: KeyboardEvent) => {
    // This Enter only confirms a word of an input method, such as Japanese. Safari
    // tells that by the key code.
    if (event.key === "Enter" && (event.isComposing || event.keyCode === 229)) {
      event.preventDefault();
    }
  };

  // The range as it was asked, whose start stays. Back gives the address a new one.
  const range = () => {
    const asked = props.results.asked()?.range;
    const same =
      asked &&
      JSON.stringify(rangeQuery(asked)) === JSON.stringify(rangeQuery(props.range));
    return same ? asked : props.range;
  };

  const manyHosts = createMemo(
    () => new Set(props.containers?.map((c) => c.host)).size > 1,
  );
  /** The hub's containers, and the chosen one also when the hub does not list it. */
  const groups = createMemo(() => {
    const all = props.containers ?? [];
    const { where } = props.search;
    const listed = !where || all.some((c) => sameContainer(c, where));
    return byHost(listed ? all : [...all, where]);
  });
  const valueOf = (c: Container) => JSON.stringify([c.host, c.container]);
  const chooseWhere = (value: string) => {
    const all = groups().flatMap(([, containers]) => containers);
    change(all.find((c) => valueOf(c) === value) ?? null);
  };

  const [chosen, setChosen] = createSignal<Line>();
  /** The chosen line, as long as it is among the results. */
  const open = createMemo(() => {
    const line = chosen();
    return line && results()?.includes(line) ? line : undefined;
  });
  const around = (line: Line) => ({
    href: addressOf(line, { choice: "around", at: line.cursor }),
    onClick: () => {
      props.results.leave(line);
      props.onResult(line);
    },
  });

  const more = () =>
    void props.results.more((change) => (list ? list.addBelow(change) : change()));
  const note = () => {
    const count = results()!.length;
    const next = props.results.next();
    const back = next === null ? "" : momentText(cursorTime(next));
    if (count > 0) {
      const matches = `${count.toLocaleString("en")} ${count === 1 ? "match" : "matches"}`;
      return back ? `${matches}, back to ${back}` : `${matches}, newest first`;
    }
    if (back) return `No match yet, back to ${back}.`;
    return (
      <span class="wrap-anywhere whitespace-pre-wrap">
        No {props.results.asked()!.range.onlyErrors ? "error lines" : "lines"} contain “
        {props.results.asked()!.text}”.
      </span>
    );
  };
  /** A list opens at the top, or at the result that the reader left it at. */
  const returnTo = () => {
    const left = props.results.left();
    return left && results()!.includes(left) ? left : "top";
  };
  const today = createToday();
  const whereId = createUniqueId();

  return (
    <LinePanels
      ref={(handle) => (panels = handle)}
      lines={results()}
      chosen={open()}
      onChosen={setChosen}
      list={() => list}
      connection={props.connection}
      phone={props.phone}
      onSheet={(close) => props.onSheet(close)}
      showHost={manyHosts()}
      around={around}
    >
      <Show
        when={props.phone}
        fallback={
          <header class="flex-none px-5 pt-4 pb-3">
            <h1 class="font-heading text-[22px] leading-tight font-medium tracking-[-0.02em]">
              Search lines
            </h1>
          </header>
        }
      >
        <header class="flex flex-none items-center gap-1 border-b border-border bg-background py-1.5 pr-3 pl-1">
          <a
            href={LIST_ADDRESS}
            aria-label="Back to containers"
            onClick={(event) => {
              if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
                return;
              }
              event.preventDefault();
              props.onBack();
            }}
            class="flex size-11 flex-none items-center justify-center rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
          >
            <ChevronLeftIcon aria-hidden="true" class="size-4.5" />
          </a>
          <h1 class="min-w-0 flex-1 truncate font-heading text-[18px] leading-normal font-medium">
            Search lines
          </h1>
        </header>
      </Show>
      <form
        role="search"
        onSubmit={enter}
        class={cn(
          "flex flex-none flex-wrap items-center gap-2.5",
          props.phone ? "px-3 py-2.5" : "px-5 pb-3",
        )}
      >
        <Input
          ref={field}
          type="search"
          enterkeyhint="search"
          maxlength={500}
          autocomplete="off"
          autocapitalize="none"
          spellcheck={false}
          aria-label="Text to search for"
          placeholder="Text in a line"
          onInput={() => {
            clearTimeout(pause);
            pause = setTimeout(() => change(), PAUSE);
          }}
          onKeyDown={onKeyDown}
          class={cn(
            "flex-[1_1_220px] border-field-border",
            // An iPhone zooms in on a field with text under 16px.
            props.phone ? "h-11.5 rounded-[10px] px-3.5 text-[16px]" : "h-9.5 rounded-lg",
          )}
        />
        <label for={whereId} class="sr-only">
          Search in
        </label>
        <select
          id={whereId}
          onChange={(event) => chooseWhere(event.currentTarget.value)}
          class={cn(
            "min-w-0 border border-field-border bg-background px-2.5 outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/20",
            props.phone
              ? "h-11.5 w-full rounded-[10px] text-[16px]"
              : "h-9.5 max-w-60 rounded-lg",
          )}
        >
          <option value="" selected={!props.search.where}>
            All containers
          </option>
          <For each={groups()}>
            {([host, containers]) => (
              <optgroup label={host || "No host name"}>
                <For each={containers}>
                  {(c) => (
                    <option
                      value={valueOf(c)}
                      selected={sameContainer(c, props.search.where)}
                    >
                      {c.container}
                    </option>
                  )}
                </For>
              </optgroup>
            )}
          </For>
        </select>
      </form>
      <Show when={!props.phone}>
        <RangeBar
          searching
          range={range()}
          onRange={(to) => change(props.search.where, to)}
          today={today()}
          wrap={props.wrap}
          onWrap={(wrap) => {
            const apply = () => props.onWrap(wrap);
            if (list) list.relayout(apply);
            else apply();
          }}
        />
      </Show>
      <ConnectionBanner connection={props.connection} />
      <div
        ref={box}
        role="region"
        aria-label="Results"
        tabindex="-1"
        class="flex min-h-0 flex-1 flex-col outline-none"
      >
        <Show
          when={props.results.asked()}
          fallback={
            <Message title="Search the stored lines" under>
              Type what to look for. Capital and small letters match each other.
            </Message>
          }
        >
          <Show when={!results()}>
            <Show
              when={props.results.error()}
              fallback={
                <p role="status" class="px-5 py-4 text-muted-foreground max-md:px-3">
                  {props.connection.lost() ? "Waiting for the hub…" : "Searching…"}
                </p>
              }
            >
              {(message) => (
                <div class="p-5 max-md:p-3">
                  <Failure onRetry={() => void props.results.more()}>{message()}</Failure>
                </div>
              )}
            </Show>
          </Show>
        </Show>
        {/* Keyed: each search gets a list of its own. */}
        <Show when={results() && props.results.asked()?.number} keyed>
          <LineList
            ref={(handle) => (list = handle)}
            label="Matches"
            lines={results()!}
            chosen={open()}
            onChoose={(line) => panels.toggle(line)}
            today={today()}
            wrap={props.wrap}
            phone={props.phone}
            named={{ host: manyHosts() }}
            opensAt={returnTo()}
            focusOpened
            below={{
              label: props.results.next() === null ? undefined : "Search older lines",
              loadingText: "Searching older lines",
              loading: props.results.loading(),
              error: props.results.error(),
              retry: true,
              onLoad: more,
              note: <span role="status">{note()}</span>,
            }}
          />
        </Show>
      </div>
      <Show when={props.phone}>
        <PhoneRangeBar
          searching
          range={range()}
          onRange={(to) => change(props.search.where, to)}
        />
      </Show>
    </LinePanels>
  );
}
