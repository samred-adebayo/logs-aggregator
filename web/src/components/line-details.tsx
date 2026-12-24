import { createTreeCollection } from "@ark-ui/solid/tree-view";
import ArrowDownIcon from "lucide-solid/icons/arrow-down";
import ArrowUpIcon from "lucide-solid/icons/arrow-up";
import XIcon from "lucide-solid/icons/x";
import {
  createEffect,
  createMemo,
  createSignal,
  ErrorBoundary,
  For,
  type JSX,
  on,
  onCleanup,
  Show,
} from "solid-js";

import { Button, type ButtonProps } from "@/components/ui/button/button";
import {
  JsonTreeViewRoot,
  JsonTreeViewTree,
} from "@/components/ui/json-tree-view/json-tree-view";
import {
  SegmentGroup,
  SegmentGroupItem,
} from "@/components/ui/segment-group/segment-group";
import { cn } from "@/lib/utils";

import type { Line } from "../api";
import {
  branchesTo,
  type JsonLine,
  type JsonNode,
  jsonNodes,
  readJson,
} from "../json-line";
import { localTime } from "../time";
import { Failure, pill } from "./message";

/**
 * Everything the hub knows about one line. It fills the box that it is put in, and on a
 * phone it is as high as it needs to be, up to the height of that box.
 */
export function LineDetails(props: {
  line: Line;
  /** Show the host, for lines that can come from several. */
  showHost?: boolean;
  /**
   * For a line among those of several containers: names its container, and offers the
   * lines around it there.
   */
  around?: { href: string; onClick: () => void } | undefined;
  /** Left out at the first and the last line, where the button is disabled. */
  onPrevious?: () => void;
  onNext?: () => void;
  onClose: () => void;
  /** In the sheet of a phone: larger targets, and no previous and next. */
  phone?: boolean;
}) {
  let body!: HTMLDivElement;
  const json = createMemo(() => readJson(props.line.text));
  // Kept here, so that it stays as it is while the reader moves between lines.
  const [view, setView] = createSignal("tree");
  createEffect(
    on(
      () => props.line,
      () => (body.scrollTop = 0),
      { defer: true },
    ),
  );

  /**
   * A swipe down closes the sheet, but not one that began on text that was scrolled: a
   * finger that scrolls back to the start easily goes on. `data-no-drag` is the sheet's
   * own way to leave a touch alone.
   */
  const noteScrolled = (event: PointerEvent) => {
    let scrolled = false;
    for (let at = event.target as Element | null; at; at = at.parentElement) {
      if (at.scrollTop > 0) scrolled = true;
      if (at === body) break;
    }
    body.toggleAttribute("data-no-drag", scrolled);
  };

  const fields = (): [name: string, value: string][] => {
    const line = props.line;
    const all: [string, string][] = [
      ["Container", props.around ? line.container : ""],
      ["Local time", localTime(line.time)],
      ["UTC time", line.time],
      ["Stream", line.stream],
      ["Host", props.showHost ? line.host : ""],
      [
        "Compose service",
        [line.compose_project, line.compose_service].filter(Boolean).join(" / "),
      ],
      ["Container ID", line.container_id],
    ];
    return all.filter(([, value]) => value);
  };

  return (
    <section
      aria-label="Line details"
      class={cn("flex flex-col", props.phone ? "min-h-0" : "size-full bg-page")}
    >
      <div
        class={cn(
          "flex flex-none items-center gap-2",
          props.phone ? "pt-1.5 pr-2 pb-2 pl-4" : "border-b border-border px-4 py-3.5",
        )}
      >
        <h2 class="flex-1 truncate font-heading text-base leading-normal font-medium">
          Line details
        </h2>
        <Show when={!props.phone}>
          <HeadButton
            label="Previous line"
            disabled={!props.onPrevious}
            onClick={() => props.onPrevious?.()}
          >
            <ArrowUpIcon />
          </HeadButton>
          <HeadButton
            label="Next line"
            disabled={!props.onNext}
            onClick={() => props.onNext?.()}
          >
            <ArrowDownIcon />
          </HeadButton>
        </Show>
        <HeadButton
          label="Close line details"
          onClick={() => props.onClose()}
          class={
            props.phone
              ? "size-11 bg-transparent text-muted-foreground shadow-none [&_svg]:size-4.5!"
              : undefined
          }
        >
          <XIcon />
        </HeadButton>
      </div>

      <div
        ref={body}
        onPointerDown={noteScrolled}
        class={cn(
          "flex min-h-0 flex-1 flex-col gap-4 overflow-auto",
          props.phone ? "overscroll-contain px-4 pb-4" : "p-4",
        )}
      >
        {/* A real link, so it can also be opened in a new tab. */}
        <Show when={props.around}>
          {(around) => (
            <a
              href={around().href}
              onClick={(event) => {
                if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
                  return;
                }
                event.preventDefault();
                around().onClick();
              }}
              class={cn(
                "flex-none self-start rounded-[3px] text-brand underline outline-none focus-visible:ring-2 focus-visible:ring-ring",
                props.phone && "py-2.5",
              )}
            >
              Show the lines around it
            </a>
          )}
        </Show>
        {/* Keyed: each line gets a tree of its own, open at its first levels. */}
        <Show
          when={json()}
          keyed
          fallback={<Text phone={props.phone}>{props.line.text}</Text>}
        >
          {(parsed) => (
            <div class="flex flex-col items-start gap-2">
              <SegmentGroup
                aria-label="Show JSON as"
                value={view()}
                onValueChange={({ value }) => setView(value!)}
                class="gap-0 rounded-[9px] bg-segments-dark p-0.75 [&_[data-part=indicator]]:rounded-[7px] [&_[data-part=indicator]]:shadow-none"
              >
                <For each={["Tree", "Raw"]}>
                  {(name) => (
                    <SegmentGroupItem
                      value={name.toLowerCase()}
                      class={cn(
                        "rounded-[7px] px-3.5 font-normal text-segment data-[state=checked]:font-medium",
                        props.phone ? "h-9.5 text-[14px]" : "h-7",
                      )}
                    >
                      {name}
                    </SegmentGroupItem>
                  )}
                </For>
              </SegmentGroup>
              <Show
                when={view() === "tree"}
                fallback={
                  <Text phone={props.phone} short>
                    {props.line.text}
                  </Text>
                }
              >
                <Show when={differences(parsed)}>
                  {(list) => (
                    <p class="text-muted-foreground">
                      The tree differs from the line: {list()}. Raw shows the line as it
                      is.
                    </p>
                  )}
                </Show>
                <ErrorBoundary
                  fallback={
                    <>
                      <p class="text-muted-foreground">
                        This line can't be drawn as a tree, so here is its text.
                      </p>
                      <Text phone={props.phone} short>
                        {props.line.text}
                      </Text>
                    </>
                  }
                >
                  <Tree value={parsed.value} phone={props.phone} />
                </ErrorBoundary>
              </Show>
            </div>
          )}
        </Show>
        <dl
          class={props.phone ? "flex flex-wrap gap-x-8 gap-y-3" : "flex flex-col gap-3"}
        >
          <For each={fields()}>
            {([name, value]) => (
              <div class={props.phone && !SHORT.has(name) ? "w-full" : undefined}>
                <dt class="text-muted-foreground">{name}</dt>
                <dd class="wrap-anywhere">{value}</dd>
              </div>
            )}
          </For>
        </dl>
      </div>

      <CopyLine line={props.line} phone={props.phone} />
    </section>
  );
}

/** The fields that stand next to each other on a phone. */
const SHORT = new Set(["Container", "Stream", "Host", "Compose service"]);

/** How a tree of this line differs from the line, in words, or "" when it does not. */
function differences(line: JsonLine): string {
  const all = [
    line.roundsNumber && "a number is too long and is rounded",
    line.dropsSign && "-0 is shown as 0",
    line.repeatsKey && "a key is there more than once and only the last one is shown",
    line.movesKey && "keys that are whole numbers come first",
  ].filter((text) => text !== false);
  const last = all.pop() ?? "";
  return all.length > 0 ? `${all.join(", ")}, and ${last}` : last;
}

function HeadButton(props: ButtonProps & { label: string }) {
  return (
    <Button
      variant="outline"
      size="icon"
      aria-label={props.label}
      title={props.label}
      disabled={props.disabled}
      onClick={props.onClick}
      class={cn(pill, "size-8.5", props.class)}
    >
      {props.children}
    </Button>
  );
}

const box = "w-full rounded-[10px] border border-border bg-background";
/** On a phone a long tree or text scrolls in its own box, so the rest stays near. */
const phoneBox = "bg-page";
const shortBox = "max-h-85 overflow-auto";

/** Log text is untrusted. Solid writes it as text, never as HTML. */
function Text(props: { children: JSX.Element; phone?: boolean; short?: boolean }) {
  return (
    <div
      class={cn(
        box,
        "p-3 wrap-anywhere whitespace-pre-wrap [font-variant-ligatures:none]",
        props.phone && cn(phoneBox, props.short && shortBox),
      )}
    >
      {props.children}
    </div>
  );
}

function Tree(props: { value: unknown; phone?: boolean }) {
  const root = createMemo(() => jsonNodes(props.value));
  const open = createMemo(() => branchesTo(props.phone ? 1 : 2, root()));
  // Every branch that was open at some time. For each row it draws, the component goes
  // through all the rows it knows, so it gets to know a branch's rows when that opens:
  // a line with 20,000 objects took 10 seconds to open otherwise.
  const known = createMemo(() => new Set(open()));
  // The component makes its rows from `data`. Its types don't mention it, but it
  // also takes them ready-made, which jsonNodes explains.
  const rows = createMemo(() => {
    const isKnown = known();
    return {
      collection: createTreeCollection<JsonNode>({
        nodeToValue: (node) => node.id,
        nodeToString: (node) => node.keyPath.at(-1) ?? "",
        nodeToChildren: (node) =>
          (node.id === "" || isKnown.has(node.id) ? node.children : undefined) ?? [],
        // The type wants a number, but only undefined means "not a branch".
        nodeToChildrenCount: (node) => (node.children?.length || undefined) as number,
        rootNode: { ...root(), id: "", keyPath: [], children: [root()] },
      }),
    };
  });
  return (
    <div
      class={cn(
        box,
        "px-0.5 py-2 [font-variant-ligatures:none]",
        props.phone && cn(phoneBox, shortBox),
      )}
    >
      <JsonTreeViewRoot
        data={null}
        {...rows()}
        defaultExpandedValue={open()}
        onExpandedChange={({ expandedValue }) => {
          for (const id of expandedValue) known().add(id);
        }}
      >
        <JsonTreeViewTree
          aria-label="JSON"
          indentGuide={false}
          class={cn(
            "**:data-line:gap-1.5 **:data-line:py-0.5 **:data-line:pr-1.5 **:data-[kind=key]:font-medium",
            "**:data-[part=branch-control]:items-center",
            props.phone
              ? "**:data-[part=branch-control]:min-h-10 **:data-[part=item]:min-h-7"
              : "**:data-[part=branch-control]:min-h-6.5 **:data-[part=item]:min-h-6",
          )}
        />
      </JsonTreeViewRoot>
    </div>
  );
}

/** Copies the line's text as the hub sent it, never text made from the tree. */
function CopyLine(props: { line: Line; phone?: boolean }) {
  const [state, setState] = createSignal<"copied" | "refused">();
  let timer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(timer));
  createEffect(
    on(
      () => props.line,
      () => setState(undefined),
      { defer: true },
    ),
  );

  const copy = async () => {
    const line = props.line;
    let result: "copied" | "refused" = "copied";
    try {
      await navigator.clipboard.writeText(line.text);
    } catch {
      result = "refused";
    }
    if (line !== props.line) return;
    setState(result);
    clearTimeout(timer);
    if (result === "copied") timer = setTimeout(() => setState(undefined), 2000);
  };

  return (
    <div
      class={cn(
        "flex flex-none flex-col gap-2 px-4",
        props.phone
          ? "pb-[max(1.75rem,env(safe-area-inset-bottom))]"
          : "border-t border-border py-3",
      )}
    >
      <Show when={state() === "refused"}>
        <Failure>
          The browser did not allow copying. Select the line's text and copy it by hand.
        </Failure>
      </Show>
      <Button
        variant="outline"
        onClick={copy}
        class={
          props.phone
            ? "h-12 w-full rounded-[10px] border-field-border text-[14px]"
            : cn(pill, "h-9.5 w-full")
        }
      >
        <span aria-live="polite">{state() === "copied" ? "Copied" : "Copy line"}</span>
      </Button>
    </div>
  );
}
