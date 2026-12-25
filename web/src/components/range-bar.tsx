import {
  createEffect,
  createSignal,
  createUniqueId,
  For,
  type JSX,
  Show,
} from "solid-js";

import { Checkbox, CheckboxLabel } from "@/components/ui/checkbox/checkbox";
import { Input } from "@/components/ui/input/input";
import {
  SegmentGroup,
  SegmentGroupItem,
} from "@/components/ui/segment-group/segment-group";
import { cn } from "@/lib/utils";

import {
  aroundText,
  cursorTime,
  customRange,
  fromField,
  lastMinute,
  type Range,
  rangeFor,
  sinceText,
  toField,
  withErrors,
} from "../time";

/** Each choice, and its name on a phone, where nothing around it explains it. */
const CHOICES: [Choice, string, string][] = [
  ["latest", "Latest", "Latest"],
  ["15m", "15 min", "Last 15 min"],
  ["1h", "1 hour", "Last hour"],
  ["24h", "24 hours", "Last 24 hours"],
  ["custom", "Custom", "Custom"],
];

type Choice = Exclude<Range["choice"], "around">;

/** A search looks through everything stored, so there the latest is "Any time". */
const choices = (searching?: boolean) =>
  searching
    ? CHOICES.map(([choice, ...names]): [Choice, string, string] =>
        choice === "latest" ? [choice, "Any time", "Any time"] : [choice, ...names],
      )
    : CHOICES;

/** The name of the range around a line, which none of the choices is. */
const aroundName = (range: Range) => aroundText(cursorTime(range.at!));

/** The time range and the wrapping of the lines, above the list. */
export function RangeBar(props: {
  range: Range;
  onRange: (range: Range) => void;
  /** Today's local day, to leave it out of "Since 13:48". */
  today: string;
  wrap: boolean;
  onWrap: (wrap: boolean) => void;
  searching?: boolean;
}) {
  /** Another range keeps “Only errors”. */
  const choose = (range: Range) =>
    props.onRange(withErrors(range, props.range.onlyErrors));
  return (
    <div class="flex flex-wrap items-center gap-x-3.5 gap-y-2.5 border-b border-rule px-5 pb-3.5">
      <SegmentGroup
        aria-label="Time range"
        value={props.range.choice}
        onValueChange={({ value }) => choose(rangeFor(value as Choice))}
        class="rounded-[11px] bg-segments p-0.75 [&_[data-part=indicator]]:rounded-lg [&_[data-part=indicator]]:shadow-[0_0_0_1px_var(--border),0_1px_2px_rgba(27,31,46,.06)]"
      >
        <For each={choices(props.searching)}>
          {([choice, label]) => (
            <SegmentGroupItem
              value={choice}
              class="h-7.5 rounded-lg font-normal text-segment data-[state=checked]:font-medium"
            >
              {label}
            </SegmentGroupItem>
          )}
        </For>
      </SegmentGroup>
      <Show
        when={props.range.choice === "custom"}
        fallback={
          <Show
            when={props.range.choice === "around"}
            fallback={
              <Show when={props.range.start}>
                {(start) => (
                  <span class="text-muted-foreground">
                    {sinceText(start(), props.today)}
                  </span>
                )}
              </Show>
            }
          >
            <span class="text-muted-foreground">{aroundName(props.range)}</span>
          </Show>
        }
      >
        <CustomRange range={props.range} onRange={choose} />
      </Show>
      <OnlyErrors
        range={props.range}
        onRange={(range) => props.onRange(range)}
        class="ml-auto min-h-8.5"
      />
      <Checkbox
        brand
        checked={props.wrap}
        onCheckedChange={({ checked }) => props.onWrap(checked === true)}
        class="min-h-8.5 cursor-pointer"
      >
        <CheckboxLabel>Wrap lines</CheckboxLabel>
      </Checkbox>
    </div>
  );
}

/**
 * The time range on a phone, at the bottom of the screen. It is the phone's own picker.
 * Below it there is room for the bar that a phone draws at its edge.
 */
export function PhoneRangeBar(props: {
  range: Range;
  onRange: (range: Range) => void;
  /** Shown above the controls. */
  children?: JSX.Element;
  /** Shown beside the range. */
  beside?: JSX.Element;
  searching?: boolean;
}) {
  const choose = (range: Range) =>
    props.onRange(withErrors(range, props.range.onlyErrors));
  return (
    <footer class="flex flex-none flex-col gap-2.5 border-t border-border bg-background px-3 pt-2.5 pb-[max(1.75rem,env(safe-area-inset-bottom))]">
      {props.children}
      <OnlyErrors
        range={props.range}
        onRange={(range) => props.onRange(range)}
        class="min-h-11"
      />
      <Show when={props.range.choice === "custom"}>
        <CustomRange range={props.range} onRange={choose} phone />
      </Show>
      <div class="flex gap-2.5">
        <select
          aria-label="Time range"
          value={props.range.choice}
          onChange={(event) => choose(rangeFor(event.currentTarget.value as Choice))}
          class="h-11.5 min-w-0 flex-1 rounded-[10px] border border-field-border bg-background px-2.5 text-[16px] outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/20"
        >
          <Show when={props.range.choice === "around"}>
            <option value="around" selected>
              {aroundName(props.range)}
            </option>
          </Show>
          <For each={choices(props.searching)}>
            {([choice, , label]) => (
              <option value={choice} selected={props.range.choice === choice}>
                {label}
              </option>
            )}
          </For>
        </select>
        {props.beside}
      </div>
    </footer>
  );
}

/** The switch that leaves only the error lines. */
function OnlyErrors(props: {
  range: Range;
  onRange: (range: Range) => void;
  class: string;
}) {
  return (
    <Checkbox
      brand
      checked={!!props.range.onlyErrors}
      onCheckedChange={({ checked }) =>
        props.onRange(withErrors(props.range, checked === true))
      }
      class={cn("cursor-pointer", props.class)}
    >
      <CheckboxLabel>Only errors</CheckboxLabel>
    </Checkbox>
  );
}

/**
 * The two fields of a custom range. They are read when one of them is left or on
 * Enter, not while typing: half a date would ask the hub for lines nobody wants.
 */
function CustomRange(props: {
  range: Range;
  onRange: (range: Range) => void;
  phone?: boolean;
}) {
  let from!: HTMLInputElement;
  let to!: HTMLInputElement;
  const [problem, setProblem] = createSignal<string>();

  const shown = () => [toField(props.range.start!), toField(lastMinute(props.range))];
  createEffect(() => {
    const [start, end] = shown();
    // Writing to a field moves its cursor, so leave it when it already fits.
    if (from.value !== start) from.value = start!;
    if (to.value !== end) to.value = end!;
    setProblem(undefined);
  });

  const apply = () => {
    const [shownFrom, shownTo] = shown();
    if (from.value === shownFrom && to.value === shownTo) return setProblem(undefined);
    // A field that was left alone keeps its time: when the clocks go back, two times
    // look the same in it, and reading it would give the first.
    const start = from.value === shownFrom ? props.range.start! : fromField(from.value);
    const end = to.value === shownTo ? lastMinute(props.range) : fromField(to.value);
    if (Number.isNaN(start) || Number.isNaN(end)) {
      setProblem("Fill in both dates and times.");
    } else if (start > end) {
      setProblem("“From” is after “to”.");
    } else {
      setProblem(undefined);
      props.onRange(customRange(start, end));
    }
  };

  const ids = { from: createUniqueId(), to: createUniqueId(), problem: createUniqueId() };
  const field = {
    type: "datetime-local",
    // Four digits for the year, which is all that the hub's API takes.
    max: "9999-12-31T23:59",
    get class() {
      return cn(
        "border-field-border bg-background",
        // An iPhone zooms in on a field with text under 16px.
        props.phone
          ? "h-11.5 w-full rounded-[10px] px-2.5 text-[16px]"
          : "h-8.5 w-auto rounded-lg px-2",
      );
    },
    onBlur: apply,
    onKeyDown: (event: KeyboardEvent) => {
      if (event.key === "Enter") apply();
    },
  } as const;
  const invalid = () => (problem() ? "true" : undefined);
  const describedBy = () => (problem() ? ids.problem : undefined);

  return (
    <div
      class={cn(
        "gap-2 text-muted-foreground",
        props.phone
          ? "grid grid-cols-[auto_minmax(0,1fr)] items-center"
          : "flex flex-wrap items-center",
      )}
    >
      <label for={ids.from}>From</label>
      <Input
        ref={from}
        id={ids.from}
        {...field}
        aria-invalid={invalid()}
        aria-describedby={describedBy()}
      />
      <label for={ids.to}>to</label>
      <Input
        ref={to}
        id={ids.to}
        {...field}
        aria-invalid={invalid()}
        aria-describedby={describedBy()}
      />
      <span
        id={ids.problem}
        role="alert"
        class="col-span-2 text-destructive empty:hidden"
      >
        {problem()}
      </span>
    </div>
  );
}
