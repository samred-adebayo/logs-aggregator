/**
 * SegmentGroup — a segmented control: radio semantics with a sliding
 * selection indicator (Ark UI segment-group).
 *
 * Usage:
 *   <SegmentGroup defaultValue="week">
 *     <SegmentGroupItem value="day">Day</SegmentGroupItem>
 *     <SegmentGroupItem value="week">Week</SegmentGroupItem>
 *     <SegmentGroupItem value="month">Month</SegmentGroupItem>
 *   </SegmentGroup>
 */
import { SegmentGroup as SegmentGroupPrimitive } from "@ark-ui/solid/segment-group";
import { type ComponentProps, mergeProps, splitProps } from "solid-js";

import { cn } from "@/lib/utils";

const rootClass = [
  "relative isolate inline-flex w-fit items-center gap-0.5 rounded-lg bg-muted p-1",
  "data-[orientation=vertical]:flex-col data-[orientation=vertical]:items-stretch",
  "data-disabled:opacity-50",
];

/** Root + the sliding indicator. Children are SegmentGroupItems. */
function SegmentGroup(props: ComponentProps<typeof SegmentGroupPrimitive.Root>) {
  // Ark defaults to vertical; a segmented control reads as a row.
  const merged = mergeProps({ orientation: "horizontal" as const }, props);
  const [local, rest] = splitProps(merged, ["class", "children"]);
  return (
    <SegmentGroupPrimitive.Root
      data-slot="segment-group"
      class={cn(rootClass, local.class)}
      {...rest}
    >
      <SegmentGroupIndicator />
      {local.children}
    </SegmentGroupPrimitive.Root>
  );
}

/** Pair with `useSegmentGroup()` (pass orientation: "horizontal" there). */
function SegmentGroupRootProvider(
  props: ComponentProps<typeof SegmentGroupPrimitive.RootProvider>,
) {
  const [local, rest] = splitProps(props, ["class", "children"]);
  return (
    <SegmentGroupPrimitive.RootProvider
      data-slot="segment-group"
      class={cn(rootClass, local.class)}
      {...rest}
    >
      <SegmentGroupIndicator />
      {local.children}
    </SegmentGroupPrimitive.RootProvider>
  );
}

function SegmentGroupIndicator(
  props: ComponentProps<typeof SegmentGroupPrimitive.Indicator>,
) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <SegmentGroupPrimitive.Indicator
      data-slot="segment-group-indicator"
      class={cn(
        // Ark sets --left/--top/--width/--height to the checked item's box.
        "absolute top-(--top) left-(--left) -z-10 h-(--height) w-(--width) rounded-md bg-background shadow-sm",
        "transition-[left,top,width,height] duration-200 ease-out",
        local.class,
      )}
      {...rest}
    />
  );
}

function SegmentGroupLabel(props: ComponentProps<typeof SegmentGroupPrimitive.Label>) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <SegmentGroupPrimitive.Label
      data-slot="segment-group-label"
      class={cn("text-sm leading-none font-medium", local.class)}
      {...rest}
    />
  );
}

/** Item with its text, (hidden) control and hidden input baked in. */
function SegmentGroupItem(props: ComponentProps<typeof SegmentGroupPrimitive.Item>) {
  const [local, rest] = splitProps(props, ["class", "children"]);
  return (
    <SegmentGroupPrimitive.Item
      data-slot="segment-group-item"
      class={cn(
        "relative flex h-7 cursor-pointer items-center justify-center gap-1.5 rounded-md px-3 text-sm font-medium whitespace-nowrap select-none",
        "text-muted-foreground transition-colors hover:text-foreground",
        "data-[state=checked]:text-foreground",
        "data-focus-visible:ring-2 data-focus-visible:ring-ring/40",
        "data-disabled:cursor-not-allowed data-disabled:opacity-50",
        "[&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
        local.class,
      )}
      {...rest}
    >
      <SegmentGroupPrimitive.ItemText class="inline-flex items-center gap-1.5">
        {local.children}
      </SegmentGroupPrimitive.ItemText>
      <SegmentGroupPrimitive.ItemControl class="hidden" />
      <SegmentGroupPrimitive.ItemHiddenInput />
    </SegmentGroupPrimitive.Item>
  );
}

const SegmentGroupContext = SegmentGroupPrimitive.Context;

export {
  SegmentGroup,
  SegmentGroupRootProvider,
  SegmentGroupIndicator,
  SegmentGroupLabel,
  SegmentGroupItem,
  SegmentGroupContext,
};
export { useSegmentGroup, useSegmentGroupContext } from "@ark-ui/solid/segment-group";
