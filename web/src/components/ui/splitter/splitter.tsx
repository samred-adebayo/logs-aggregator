/**
 * Splitter — resizable panels with draggable / keyboard-adjustable handles
 * (Ark UI splitter). The shadcn "Resizable" equivalent.
 *
 * Usage:
 *   <Splitter panels={[{ id: "nav", minSize: 15 }, { id: "main" }]} defaultSize={[25, 75]}>
 *     <SplitterPanel id="nav">…</SplitterPanel>
 *     <SplitterResizeTrigger id="nav:main" />
 *     <SplitterPanel id="main">…</SplitterPanel>
 *   </Splitter>
 *
 *   <Splitter orientation="vertical" …>  // stacked
 *   <SplitterResizeTrigger id="a:b" withHandle />  // visible grip
 */
import { Splitter as SplitterPrimitive } from "@ark-ui/solid/splitter";
import GripVerticalIcon from "lucide-solid/icons/grip-vertical";
import { type ComponentProps, Show, splitProps } from "solid-js";

import { cn } from "@/lib/utils";

const rootClass = "flex size-full data-[orientation=vertical]:flex-col";

function Splitter(props: ComponentProps<typeof SplitterPrimitive.Root>) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <SplitterPrimitive.Root
      data-slot="splitter"
      class={cn(rootClass, local.class)}
      {...rest}
    />
  );
}

/** Pair with `useSplitter()` to read/set sizes from outside. */
function SplitterRootProvider(
  props: ComponentProps<typeof SplitterPrimitive.RootProvider>,
) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <SplitterPrimitive.RootProvider
      data-slot="splitter"
      class={cn(rootClass, local.class)}
      {...rest}
    />
  );
}

function SplitterPanel(props: ComponentProps<typeof SplitterPrimitive.Panel>) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <SplitterPrimitive.Panel
      data-slot="splitter-panel"
      class={cn("overflow-hidden", local.class)}
      {...rest}
    />
  );
}

interface SplitterResizeTriggerProps extends ComponentProps<
  typeof SplitterPrimitive.ResizeTrigger
> {
  /** Show a grip on the divider. */
  withHandle?: boolean;
}

function SplitterResizeTrigger(props: SplitterResizeTriggerProps) {
  const [local, rest] = splitProps(props, ["class", "withHandle", "children"]);
  return (
    <SplitterPrimitive.ResizeTrigger
      data-slot="splitter-resize-trigger"
      aria-label="Resize"
      class={cn(
        // A 1px line with a wider invisible hit area via ::after.
        "relative flex shrink-0 items-center justify-center bg-border outline-none",
        "after:absolute after:inset-0",
        "data-[orientation=horizontal]:w-px data-[orientation=horizontal]:cursor-col-resize data-[orientation=horizontal]:after:-inset-x-1.5",
        "data-[orientation=vertical]:h-px data-[orientation=vertical]:cursor-row-resize data-[orientation=vertical]:after:-inset-y-1.5",
        "transition-colors hover:bg-ring data-dragging:bg-ring",
        "focus-visible:ring-2 focus-visible:ring-ring/40",
        "data-disabled:pointer-events-none",
        local.class,
      )}
      {...rest}
    >
      {local.children}
      <Show when={local.withHandle}>
        <div
          data-slot="splitter-handle"
          class="z-10 flex h-4 w-3 items-center justify-center rounded-xs border border-border bg-background in-data-[orientation=vertical]:rotate-90"
        >
          <GripVerticalIcon class="size-2.5" />
        </div>
      </Show>
    </SplitterPrimitive.ResizeTrigger>
  );
}

const SplitterResizeTriggerIndicator = SplitterPrimitive.ResizeTriggerIndicator;
const SplitterContext = SplitterPrimitive.Context;

export {
  Splitter,
  SplitterRootProvider,
  SplitterPanel,
  SplitterResizeTrigger,
  SplitterResizeTriggerIndicator,
  SplitterContext,
};
export type { SplitterResizeTriggerProps };
export { useSplitter, useSplitterContext } from "@ark-ui/solid/splitter";
