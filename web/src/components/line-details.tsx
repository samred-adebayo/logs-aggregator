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
import { branchesTo, type JsonNode, jsonNodes, readJson } from "../json-line";
import { localTime } from "../time";
import { Failure } from "./message";

/** Everything the hub knows about one line. It fills the box that it is put in. */
export function LineDetails(props: {
  line: Line;
  /** Show the host, for a container whose lines can come from several. */
  showHost?: boolean;
  /** Left out at the first and the last line, where the button is disabled. */
  onPrevious?: () => void;
  onNext?: () => void;
  onClose: () => void;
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

  const fields = (): [name: string, value: string][] => {
    const line = props.line;
    const all: [string, string][] = [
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
    <section aria-label="Line details" class="flex size-full flex-col bg-page">
      <div class="flex flex-none items-center gap-2 border-b border-border px-4 py-3.5">
        <h2 class="flex-1 truncate font-heading text-base leading-normal font-medium">
          Line details
        </h2>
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
        <HeadButton label="Close line details" onClick={() => props.onClose()}>
          <XIcon />
        </HeadButton>
      </div>

      <div ref={body} class="flex min-h-0 flex-1 flex-col gap-4 overflow-auto p-4">
        {/* Keyed: each line gets a tree of its own, open at the first two levels. */}
        <Show when={json()} keyed fallback={<Text>{props.line.text}</Text>}>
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
                      class="h-7 rounded-[7px] px-3.5 font-normal text-segment data-[state=checked]:font-medium"
                    >
                      {name}
                    </SegmentGroupItem>
                  )}
                </For>
              </SegmentGroup>
              <Show when={view() === "tree"} fallback={<Text>{props.line.text}</Text>}>
                <Show when={parsed.roundsNumber || parsed.repeatsKey}>
                  <p class="text-muted-foreground">
                    The tree differs from the line:{" "}
                    {[
                      parsed.roundsNumber && "a number is too long and is rounded",
                      parsed.repeatsKey &&
                        "a key is there more than once and only the last one is shown",
                    ]
                      .filter(Boolean)
                      .join(", and ")}
                    . Raw shows the line as it is.
                  </p>
                </Show>
                <ErrorBoundary
                  fallback={
                    <>
                      <p class="text-muted-foreground">
                        This line can't be drawn as a tree, so here is its text.
                      </p>
                      <Text>{props.line.text}</Text>
                    </>
                  }
                >
                  <Tree value={parsed.value} />
                </ErrorBoundary>
              </Show>
            </div>
          )}
        </Show>
        <dl class="flex flex-col gap-3">
          <For each={fields()}>
            {([name, value]) => (
              <div>
                <dt class="text-muted-foreground">{name}</dt>
                <dd class="wrap-anywhere">{value}</dd>
              </div>
            )}
          </For>
        </dl>
      </div>

      <CopyLine line={props.line} />
    </section>
  );
}

/** The design's button: white, with a soft shadow in place of a border. */
const pill =
  "rounded-lg border-0 bg-background text-foreground shadow-[0_3px_4.5px_-3px_rgba(27,31,46,.12),0_0_0_.75px_rgba(27,31,46,.18)] hover:bg-table-head";

function HeadButton(props: ButtonProps & { label: string }) {
  return (
    <Button
      variant="outline"
      size="icon"
      aria-label={props.label}
      title={props.label}
      disabled={props.disabled}
      onClick={props.onClick}
      class={cn(pill, "size-8.5")}
    >
      {props.children}
    </Button>
  );
}

const box = "w-full rounded-[10px] border border-border bg-background";

/** Log text is untrusted. Solid writes it as text, never as HTML. */
function Text(props: { children: JSX.Element }) {
  return (
    <div
      class={cn(
        box,
        "p-3 wrap-anywhere whitespace-pre-wrap [font-variant-ligatures:none]",
      )}
    >
      {props.children}
    </div>
  );
}

function Tree(props: { value: unknown }) {
  const root = createMemo(() => jsonNodes(props.value));
  const open = createMemo(() => branchesTo(2, root()));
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
    <div class={cn(box, "px-0.5 py-2 [font-variant-ligatures:none]")}>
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
            "**:data-[part=branch-control]:min-h-6.5 **:data-[part=branch-control]:items-center **:data-[part=item]:min-h-6",
          )}
        />
      </JsonTreeViewRoot>
    </div>
  );
}

/** Copies the line's text as the hub sent it, never text made from the tree. */
function CopyLine(props: { line: Line }) {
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
    <div class="flex flex-none flex-col gap-2 border-t border-border px-4 py-3">
      <Show when={state() === "refused"}>
        <Failure>
          The browser did not allow copying. Select the line's text and copy it by hand.
        </Failure>
      </Show>
      <Button variant="outline" onClick={copy} class={cn(pill, "h-9.5 w-full")}>
        <span aria-live="polite">{state() === "copied" ? "Copied" : "Copy line"}</span>
      </Button>
    </div>
  );
}
