import { createEffect, createSignal, createUniqueId, For, Show } from "solid-js";

import { Checkbox, CheckboxLabel } from "@/components/ui/checkbox/checkbox";
import { Input } from "@/components/ui/input/input";
import {
  SegmentGroup,
  SegmentGroupItem,
} from "@/components/ui/segment-group/segment-group";

import {
  customRange,
  fromField,
  lastMinute,
  type Range,
  rangeFor,
  sinceText,
  toField,
} from "../time";

const CHOICES: [Range["choice"], string][] = [
  ["latest", "Latest"],
  ["15m", "15 min"],
  ["1h", "1 hour"],
  ["24h", "24 hours"],
  ["custom", "Custom"],
];

/** The time range and the wrapping of the lines, above the list. */
export function RangeBar(props: {
  range: Range;
  onRange: (range: Range) => void;
  /** Today's local day, to leave it out of "Since 13:48". */
  today: string;
  wrap: boolean;
  onWrap: (wrap: boolean) => void;
}) {
  return (
    <div class="flex flex-wrap items-center gap-x-3.5 gap-y-2.5 border-b border-rule px-5 pb-3.5">
      <SegmentGroup
        aria-label="Time range"
        value={props.range.choice}
        onValueChange={({ value }) => props.onRange(rangeFor(value as Range["choice"]))}
        class="rounded-[11px] bg-segments p-0.75 [&_[data-part=indicator]]:rounded-lg [&_[data-part=indicator]]:shadow-[0_0_0_1px_var(--border),0_1px_2px_rgba(27,31,46,.06)]"
      >
        <For each={CHOICES}>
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
          <Show when={props.range.start}>
            {(start) => (
              <span class="text-muted-foreground">{sinceText(start(), props.today)}</span>
            )}
          </Show>
        }
      >
        <CustomRange range={props.range} onRange={(range) => props.onRange(range)} />
      </Show>
      <Checkbox
        brand
        checked={props.wrap}
        onCheckedChange={({ checked }) => props.onWrap(checked === true)}
        class="ml-auto min-h-8.5 cursor-pointer"
      >
        <CheckboxLabel>Wrap lines</CheckboxLabel>
      </Checkbox>
    </div>
  );
}

/**
 * The two fields of a custom range. They are read when one of them is left or on
 * Enter, not while typing: half a date would ask the hub for lines nobody wants.
 */
function CustomRange(props: { range: Range; onRange: (range: Range) => void }) {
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
    const [start, end] = [fromField(from.value), fromField(to.value)];
    if (Number.isNaN(start) || Number.isNaN(end)) {
      setProblem("Fill in both dates and times.");
    } else if (start > end) {
      setProblem("“From” is after “to”.");
    } else {
      setProblem(undefined);
      const [shownFrom, shownTo] = shown();
      if (from.value === shownFrom && to.value === shownTo) return;
      props.onRange(customRange(start, end));
    }
  };

  const ids = { from: createUniqueId(), to: createUniqueId(), problem: createUniqueId() };
  const field = {
    type: "datetime-local",
    // Four digits for the year, which is all that the hub's API takes.
    max: "9999-12-31T23:59",
    class: "h-8.5 w-auto rounded-lg border-field-border bg-background px-2",
    onBlur: apply,
    onKeyDown: (event: KeyboardEvent) => {
      if (event.key === "Enter") apply();
    },
  } as const;
  const invalid = () => (problem() ? "true" : undefined);
  const describedBy = () => (problem() ? ids.problem : undefined);

  return (
    <div class="flex flex-wrap items-center gap-2 text-muted-foreground">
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
      <span id={ids.problem} role="alert" class="text-destructive empty:hidden">
        {problem()}
      </span>
    </div>
  );
}
