/**
 * Drawer — Ark UI's drawer machine: a draggable panel with swipe-to-dismiss
 * and snap points. Use Sheet for a plain (non-draggable) side panel.
 *
 * The edge is set on the root via `swipeDirection` ("down" by default, also
 * "up" | "start" | "end"); Ark reflects the resolved physical side
 * (up / down / left / right, RTL-aware) as `data-swipe-direction`, which the styles below key off.
 *
 * Usage:
 *   <Drawer>
 *     <DrawerTrigger asChild={(p) => <Button {...p()}>Open</Button>} />
 *     <DrawerContent>
 *       <DrawerHeader>
 *         <DrawerTitle>Move goal</DrawerTitle>
 *         <DrawerDescription>Set your daily activity goal.</DrawerDescription>
 *       </DrawerHeader>
 *       …
 *       <DrawerFooter>
 *         <DrawerClose />
 *       </DrawerFooter>
 *     </DrawerContent>
 *   </Drawer>
 *
 *   <Drawer snapPoints={[0.25, 0.5, 1]} defaultSnapPoint={0.5}>…</Drawer>
 *   <Drawer swipeDirection="end">…</Drawer>
 */
import { Drawer as DrawerPrimitive } from "@ark-ui/solid/drawer";
import XIcon from "lucide-solid/icons/x";
import { type ComponentProps, Show, splitProps } from "solid-js";
import { Portal } from "solid-js/web";

import { buttonVariants } from "@/components/ui/button/button";
import { cn } from "@/lib/utils";

const Drawer = DrawerPrimitive.Root;

/** Pair with `useDrawer()` to control it from outside. */
const DrawerRootProvider = DrawerPrimitive.RootProvider;

function DrawerTrigger(props: ComponentProps<typeof DrawerPrimitive.Trigger>) {
  return <DrawerPrimitive.Trigger data-slot="drawer-trigger" {...props} />;
}

function DrawerClose(props: ComponentProps<typeof DrawerPrimitive.CloseTrigger>) {
  const [local, rest] = splitProps(props, ["class", "children"]);
  return (
    <DrawerPrimitive.CloseTrigger
      data-slot="drawer-close"
      class={cn(buttonVariants({ variant: "outline" }), local.class)}
      {...rest}
    >
      {local.children ?? "Close"}
    </DrawerPrimitive.CloseTrigger>
  );
}

function DrawerOverlay(props: ComponentProps<typeof DrawerPrimitive.Backdrop>) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <DrawerPrimitive.Backdrop
      data-slot="drawer-overlay"
      class={cn(
        "fixed inset-0 z-50 bg-foreground/10 backdrop-blur-xs",
        "data-[state=open]:animate-in data-[state=open]:fade-in-0",
        "data-[state=closed]:animate-out data-[state=closed]:fade-out-0",
        local.class,
      )}
      {...rest}
    />
  );
}

function DrawerGrabber(props: ComponentProps<typeof DrawerPrimitive.Grabber>) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <DrawerPrimitive.Grabber
      data-slot="drawer-grabber"
      class={cn(
        "flex h-6 w-full shrink-0 cursor-grab items-center justify-center active:cursor-grabbing",
        // Side drawers drag from anywhere; the handle only reads on top/bottom.
        "group-data-[swipe-direction=left]/drawer:hidden group-data-[swipe-direction=right]/drawer:hidden",
        local.class,
      )}
      {...rest}
    >
      <DrawerPrimitive.GrabberIndicator
        data-slot="drawer-grabber-indicator"
        class="h-1.5 w-12 rounded-full bg-foreground/15"
      />
    </DrawerPrimitive.Grabber>
  );
}

interface DrawerContentProps extends ComponentProps<typeof DrawerPrimitive.Content> {
  /** Render the drag handle (top/bottom drawers only). Defaults to true. */
  showGrabber?: boolean;
  /** Render an × button in the corner. Defaults to false. */
  showCloseButton?: boolean;
}

function DrawerContent(props: DrawerContentProps) {
  const [local, rest] = splitProps(props, [
    "class",
    "children",
    "showGrabber",
    "showCloseButton",
  ]);
  return (
    <Portal>
      <DrawerOverlay />
      <DrawerPrimitive.Positioner
        data-slot="drawer-positioner"
        class={cn(
          "pointer-events-none fixed inset-0 z-50 flex",
          "data-[swipe-direction=down]:items-end data-[swipe-direction=up]:items-start",
          "data-[swipe-direction=left]:justify-start data-[swipe-direction=right]:justify-end",
        )}
      >
        <DrawerPrimitive.Content
          data-slot="drawer-content"
          class={cn(
            "group/drawer pointer-events-auto relative flex flex-col border-border bg-popover text-sm text-foreground shadow-lg outline-none",
            // Release / snap motion — Ark zeroes the duration while dragging.
            "transition-transform duration-300 ease-[cubic-bezier(0.32,0.72,0,1)]",
            "data-[state=closed]:animate-out data-[state=open]:animate-in",
            "data-[state=closed]:duration-200 data-[state=open]:duration-300",
            // Overdrag bleed: extend the surface past the edge so pulling
            // beyond the open position never reveals a gap.
            "after:pointer-events-none after:absolute after:bg-inherit",
            // Bottom
            "data-[swipe-direction=down]:max-h-[85vh] data-[swipe-direction=down]:w-full data-[swipe-direction=down]:rounded-t-xl data-[swipe-direction=down]:border-t",
            "data-[swipe-direction=down]:after:inset-x-0 data-[swipe-direction=down]:after:top-full data-[swipe-direction=down]:after:h-12",
            "data-[swipe-direction=down]:data-[state=closed]:slide-out-to-bottom data-[swipe-direction=down]:data-[state=open]:slide-in-from-bottom",
            // Top
            "data-[swipe-direction=up]:max-h-[85vh] data-[swipe-direction=up]:w-full data-[swipe-direction=up]:rounded-b-xl data-[swipe-direction=up]:border-b",
            "data-[swipe-direction=up]:after:inset-x-0 data-[swipe-direction=up]:after:bottom-full data-[swipe-direction=up]:after:h-12",
            "data-[swipe-direction=up]:data-[state=closed]:slide-out-to-top data-[swipe-direction=up]:data-[state=open]:slide-in-from-top",
            // Left
            "data-[swipe-direction=left]:h-full data-[swipe-direction=left]:w-3/4 data-[swipe-direction=left]:border-r sm:data-[swipe-direction=left]:max-w-sm",
            "data-[swipe-direction=left]:after:inset-y-0 data-[swipe-direction=left]:after:right-full data-[swipe-direction=left]:after:w-12",
            "data-[swipe-direction=left]:data-[state=closed]:slide-out-to-left data-[swipe-direction=left]:data-[state=open]:slide-in-from-left",
            // Right
            "data-[swipe-direction=right]:h-full data-[swipe-direction=right]:w-3/4 data-[swipe-direction=right]:border-l sm:data-[swipe-direction=right]:max-w-sm",
            "data-[swipe-direction=right]:after:inset-y-0 data-[swipe-direction=right]:after:left-full data-[swipe-direction=right]:after:w-12",
            "data-[swipe-direction=right]:data-[state=closed]:slide-out-to-right data-[swipe-direction=right]:data-[state=open]:slide-in-from-right",
            local.class,
          )}
          {...rest}
        >
          <Show when={local.showGrabber ?? true}>
            <DrawerGrabber />
          </Show>
          {local.children}
          <Show when={local.showCloseButton}>
            <DrawerPrimitive.CloseTrigger
              data-slot="drawer-close-icon"
              class="absolute top-3 right-3 flex size-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
            >
              <XIcon class="size-4" />
              <span class="sr-only">Close</span>
            </DrawerPrimitive.CloseTrigger>
          </Show>
        </DrawerPrimitive.Content>
      </DrawerPrimitive.Positioner>
    </Portal>
  );
}

function DrawerHeader(props: ComponentProps<"div">) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <div
      data-slot="drawer-header"
      class={cn(
        "flex flex-col gap-1.5 p-4",
        "group-data-[swipe-direction=down]/drawer:text-center group-data-[swipe-direction=up]/drawer:text-center",
        "md:text-left",
        local.class,
      )}
      {...rest}
    />
  );
}

function DrawerFooter(props: ComponentProps<"div">) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <div
      data-slot="drawer-footer"
      class={cn("mt-auto flex flex-col gap-2 p-4", local.class)}
      {...rest}
    />
  );
}

function DrawerTitle(props: ComponentProps<typeof DrawerPrimitive.Title>) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <DrawerPrimitive.Title
      data-slot="drawer-title"
      class={cn("text-base leading-none font-medium", local.class)}
      {...rest}
    />
  );
}

function DrawerDescription(props: ComponentProps<typeof DrawerPrimitive.Description>) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <DrawerPrimitive.Description
      data-slot="drawer-description"
      class={cn("text-sm text-muted-foreground", local.class)}
      {...rest}
    />
  );
}

const DrawerContext = DrawerPrimitive.Context;

export {
  Drawer,
  DrawerRootProvider,
  DrawerTrigger,
  DrawerClose,
  DrawerOverlay,
  DrawerContent,
  DrawerGrabber,
  DrawerHeader,
  DrawerFooter,
  DrawerTitle,
  DrawerDescription,
  DrawerContext,
};
export type { DrawerContentProps };
export { useDrawer, useDrawerContext } from "@ark-ui/solid/drawer";
