import {
  createEffect,
  createMemo,
  type JSX,
  on,
  onCleanup,
  onMount,
  Show,
  createSignal,
} from "solid-js";

import { Drawer, DrawerContent } from "@/components/ui/drawer/drawer";
import {
  SplitterPanel,
  SplitterResizeTrigger,
  SplitterRootProvider,
  useSplitter,
} from "@/components/ui/splitter/splitter";

import type { Line } from "../api";
import type { Connection } from "../connection";
import { createMinWidth } from "../media";
import { LineDetails } from "./line-details";
import type { LineListHandle } from "./line-list";
import { loginField } from "./login";

/** What has a use of its own for up and down. */
const USES_ARROWS =
  "input:not([type=checkbox]), textarea, select, [role=tree], [role=separator]";
/** What has a use of its own for Esc. */
const USES_ESCAPE = "input:not([type=checkbox], [type=radio]), textarea, select";

export interface LinePanelsHandle {
  /** Opens a line's details, or closes them when they are open already. */
  toggle: (line: Line) => void;
}

/**
 * A list of lines, and the details of the chosen one: beside the list, under it, or on
 * a phone in a sheet. With them go the keys Up, Down and Esc. The list is the children.
 */
export function LinePanels(props: {
  ref: (handle: LinePanelsHandle) => void;
  /** The lines in the order the list shows them. */
  lines: Line[] | undefined;
  /** The line whose details are open. */
  chosen: Line | undefined;
  onChosen: (line: Line | undefined) => void;
  /** The list, once it is there. */
  list: () => LineListHandle | undefined;
  /** A line is about to be opened. */
  onChoosing?: () => void;
  connection: Connection;
  phone: boolean;
  /** Hears how to close the sheet when it opens, and undefined when it is closed. */
  onSheet: (close: (() => void) | undefined) => void;
  /** Show the host in the details. */
  showHost: boolean;
  /** For lines of several containers: where each one is among its own container's. */
  around?: (line: Line) => { href: string; onClick: () => void };
  children: JSX.Element;
}) {
  const chosenAt = createMemo(() => {
    const line = props.chosen;
    return line ? (props.lines?.indexOf(line) ?? -1) : -1;
  });
  const choose = (line: Line) => {
    props.onChoosing?.();
    const list = props.list()!;
    // eslint-disable-next-line solid/reactivity -- the list runs it at once
    list.show(line, () => props.onChosen(line));
    // Keep the focus on the chosen line if it was in the list, and don't lose it
    // with a button that is now disabled.
    const focused = document.activeElement;
    if (!focused || focused === document.body || focused.matches(":disabled")) {
      list.focus(line);
    } else if (list.hasFocus()) list.focus(line);
  };
  const close = () => {
    const line = props.chosen;
    if (!line) return;
    // eslint-disable-next-line solid/reactivity -- the list runs it at once
    props.list()!.relayout(() => props.onChosen(undefined));
    // The sheet holds the focus until it is closed, and gives it back itself.
    if (props.phone) lastChosen = line;
    else props.list()!.focus(line);
  };
  let lastChosen: Line | undefined;
  /** The line before or after the chosen one, when there is one. */
  const neighbour = (by: 1 | -1) =>
    chosenAt() < 0 ? undefined : props.lines![chosenAt() + by];
  const move = (by: 1 | -1) => {
    const line = neighbour(by);
    if (line) choose(line);
  };
  // eslint-disable-next-line solid/reactivity -- the handle reads the props when called
  props.ref({ toggle: (line) => (line === props.chosen ? close() : choose(line)) });

  const onKeyDown = (event: KeyboardEvent) => {
    if (!props.chosen || event.defaultPrevented || props.connection.locked()) return;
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
    props.phone && props.chosen !== undefined && !props.connection.locked();
  // In an effect: the sheet's entry in the history follows from what is shown.
  createEffect(() => props.onSheet(inSheet() ? close : undefined));
  onCleanup(() => props.onSheet(undefined));
  /** The line in the sheet, which still shows it while it slides out. */
  const sheetLine = createMemo<Line | undefined>((before) => props.chosen ?? before);

  const panels = createPanels(() => !props.phone && props.chosen !== undefined);

  return (
    <SplitterRootProvider value={panels.splitter}>
      <SplitterPanel id="lines" class="flex min-h-0 flex-col">
        {props.children}
      </SplitterPanel>
      <Show when={!props.phone && props.chosen}>
        {(line) => (
          <>
            <Show when={panels.beside()}>
              <Divider
                onFocusLost={() => {
                  const line = props.chosen;
                  if (line) props.list()!.focus(line);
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
                showHost={props.showHost}
                around={props.around?.(line())}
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
          // Still chosen when the window got wider: the line is open beside the list. The
          // list is gone when Back went past it.
          const line = props.chosen ?? lastChosen;
          return line && props.lines?.includes(line)
            ? props.list()!.focusable(line)
            : null;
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
                showHost={props.showHost}
                around={props.around?.(line())}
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
