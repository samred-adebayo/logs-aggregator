import { batch, createSignal, For, onCleanup, onMount, Show } from "solid-js";

import { Button } from "@/components/ui/button/button";
import { cn } from "@/lib/utils";

import { type Container, getNewestLines, type Line } from "../api";
import { clockTime, zoneName } from "../time";
import { Failure, Message } from "./message";

/**
 * One container's newest lines. It belongs to the container it was made for: App
 * makes a new one for each choice, and an answer that comes later is dropped.
 */
export function LogView(props: { container: Container }) {
  // Oldest first, as shown. Undefined until the first answer.
  const [lines, setLines] = createSignal<Line[]>();
  const [next, setNext] = createSignal<string | null>(null);
  const [loading, setLoading] = createSignal(false);
  const [error, setError] = createSignal<string>();
  let list: LineListHandle | undefined;

  const gone = new AbortController();
  onCleanup(() => gone.abort());

  /** Reads the newest page first, and after that the page before the oldest line. */
  const load = async () => {
    if (loading()) return;
    batch(() => {
      setLoading(true);
      setError(undefined);
    });
    try {
      const page = await getNewestLines(props.container, next(), gone.signal);
      if (gone.signal.aborted) return;
      const show = () =>
        batch(() => {
          setLines((shown) => [...page.lines.toReversed(), ...(shown ?? [])]);
          setNext(page.next);
          setLoading(false);
        });
      if (list) list.keepPlace(show);
      else show();
    } catch (e) {
      if (gone.signal.aborted) return;
      batch(() => {
        setError((e as Error).message);
        setLoading(false);
      });
    }
  };
  onMount(load);

  const newest = () => lines()?.at(-1);

  return (
    <>
      <header class="border-b border-rule px-5 pt-4 pb-3.5">
        <h1 class="truncate font-heading text-[22px] leading-tight font-medium tracking-[-0.02em]">
          {props.container.container}
        </h1>
        {/* The space keeps the row's height until the image is known. */}
        <div class="truncate text-muted-foreground">{newest()?.image || "\u00a0"}</div>
        <Show when={!props.container.host}>
          <p class="text-muted-foreground">
            Some lines of this container have no host name, and they can't be read alone.
            These are its lines from every host.
          </p>
        </Show>
      </header>
      <Show
        when={lines()}
        fallback={
          <Show
            when={error()}
            fallback={
              <p role="status" class="px-5 py-4 text-muted-foreground">
                Loading lines…
              </p>
            }
          >
            {(message) => (
              <div class="p-5">
                <Failure onRetry={load}>{message()}</Failure>
              </div>
            )}
          </Show>
        }
      >
        {(shown) => (
          <Show
            when={shown().length > 0}
            fallback={
              <Message title="No lines">
                The hub has no lines from this container.
              </Message>
            }
          >
            <LineList
              ref={(handle) => (list = handle)}
              lines={shown()}
              hasOlder={next() !== null}
              loading={loading()}
              error={error()}
              onLoadOlder={load}
            />
            <footer class="flex min-h-13.75 flex-wrap items-center justify-between gap-x-3.5 gap-y-2 border-t border-rule px-5 py-2.5 text-muted-foreground">
              <span>
                {shown().length === 1
                  ? "1 line"
                  : `${shown().length.toLocaleString("en")} lines, oldest first`}
              </span>
              <span>Times are local ({zoneName(shown().at(-1)!.time)})</span>
            </footer>
          </Show>
        )}
      </Show>
    </>
  );
}

interface LineListHandle {
  /** Runs a change that adds lines above, and keeps the lines in view in place. */
  keepPlace: (change: () => void) => void;
}

function LineList(props: {
  ref: (handle: LineListHandle) => void;
  lines: Line[];
  hasOlder: boolean;
  loading: boolean;
  error: string | undefined;
  onLoadOlder: () => void;
}) {
  let scroller!: HTMLElement;
  let table!: HTMLTableElement;
  let older: HTMLButtonElement | undefined;

  // The list opens at the newest line, at the bottom. While it is there it stays
  // there, also when the window or the loaded font changes the height.
  // Only a move up means the reader left: when the list grows, a scroll that is
  // reported late also finds itself above the bottom, without having moved up.
  let atBottom = true;
  let lastTop = 0;
  const onScroll = () => {
    const top = scroller.scrollTop;
    if (scroller.scrollHeight - scroller.clientHeight - top < 2) atBottom = true;
    else if (top < lastTop) atBottom = false;
    lastTop = top;
  };
  onMount(() => {
    const sizes = new ResizeObserver(() => {
      if (atBottom) scroller.scrollTop = scroller.scrollHeight;
    });
    sizes.observe(scroller);
    sizes.observe(table);
    onCleanup(() => sizes.disconnect());
    props.ref({
      keepPlace(change) {
        const below = scroller.scrollHeight - scroller.scrollTop;
        change();
        scroller.scrollTop = scroller.scrollHeight - below;
        // The button was disabled while it loaded, or is gone now, so it lost the
        // keyboard focus. Give it back, unless the owner has moved on.
        if (document.activeElement === document.body) {
          (props.hasOlder ? older : scroller)?.focus({ preventScroll: true });
        }
      },
    });
  });

  return (
    <section
      ref={scroller}
      // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- arrow keys scroll it
      tabindex="0"
      aria-label="Lines"
      onScroll={onScroll}
      class="relative min-h-0 flex-1 overflow-auto outline-none [overflow-anchor:none] focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
    >
      <table
        ref={table}
        class="w-full min-w-140 table-fixed border-separate border-spacing-0 text-left [font-variant-ligatures:none]"
      >
        <thead>
          <tr class="*:sticky *:top-0 *:z-1 *:border-b *:border-rule *:bg-table-head *:px-3 *:py-2 *:font-normal *:text-muted-foreground">
            <th scope="col" class="w-35">
              Time
            </th>
            <th scope="col" class="w-24">
              Stream
            </th>
            <th scope="col">Line</th>
          </tr>
        </thead>
        <Show when={props.hasOlder}>
          <tbody>
            <tr>
              <td colspan="3" class="px-3 pt-3 pb-1 text-center">
                <Button
                  ref={older}
                  variant="outline"
                  loading={props.loading}
                  loadingText="Loading older lines"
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
        <tbody class="[&>tr:first-child>td]:pt-2 [&>tr:last-child>td]:pb-2">
          <For each={props.lines}>{(line) => <LineRow line={line} />}</For>
        </tbody>
      </table>
    </section>
  );
}

function LineRow(props: { line: Line }) {
  return (
    <tr data-line class="*:px-3 *:py-0.5 *:align-top hover:*:bg-page">
      <td class="text-muted-foreground">
        <span title={props.line.time}>{clockTime(props.line.time)}</span>
      </td>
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
      {/* Log text is untrusted. Solid writes it as text, never as HTML. */}
      <td class="wrap-anywhere whitespace-pre-wrap">{props.line.text}</td>
    </tr>
  );
}
