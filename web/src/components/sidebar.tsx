import SearchIcon from "lucide-solid/icons/search";
import { createMemo, createSignal, For, onCleanup, Show } from "solid-js";

import { Input } from "@/components/ui/input/input";
import { cn } from "@/lib/utils";

import { addressOf, sameContainer } from "../address";
import type { Container } from "../api";
import type { Range } from "../time";
import { Failure } from "./message";

const isApple = /Mac|iPhone|iPad/.test(navigator.userAgent);

/** Groups the containers by host, hosts in order and the nameless host last. */
function byHost(containers: Container[]): [host: string, containers: Container[]][] {
  const groups = new Map<string, Container[]>();
  for (const c of containers) groups.set(c.host, [...(groups.get(c.host) ?? []), c]);
  return [...groups].sort(([a], [b]) => {
    if (a === "" || b === "") return a === "" ? 1 : -1;
    return a.localeCompare(b);
  });
}

interface SidebarProps {
  /** Undefined until the hub has answered. */
  containers: Container[] | undefined;
  error: string | undefined;
  onRetry: () => void;
  chosen: Container | null;
  /** The chosen time range, which the entries' links keep. */
  range: Range;
  onChoose: (c: Container) => void;
}

export function Sidebar(props: SidebarProps) {
  const [search, setSearch] = createSignal("");
  const groups = createMemo(() => {
    const wanted = search().trim().toLowerCase();
    return byHost(
      (props.containers ?? []).filter((c) => c.container.toLowerCase().includes(wanted)),
    );
  });

  let find!: HTMLInputElement;
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key.toLowerCase() !== "k" || !(event.metaKey || event.ctrlKey)) return;
    event.preventDefault();
    find.focus();
    find.select();
  };
  window.addEventListener("keydown", onKeyDown);
  onCleanup(() => window.removeEventListener("keydown", onKeyDown));

  return (
    <div class="flex w-65 flex-none flex-col gap-4 py-4 pr-3 pl-4">
      <div class="flex min-h-8.5 items-center gap-2.5">
        <span
          aria-hidden="true"
          class="flex size-7 flex-col justify-center gap-0.75 rounded-[9px] bg-foreground px-1.75 *:h-0.5 *:bg-background"
        >
          <span class="w-3.5" />
          <span class="w-2.25" />
          <span class="w-3" />
        </span>
        <span class="font-heading text-[15px] font-medium">logs-aggregator</span>
      </div>

      <div class="relative text-muted-foreground">
        <SearchIcon
          aria-hidden="true"
          class="pointer-events-none absolute top-2.75 left-2.75 size-4"
        />
        <Input
          ref={find}
          type="text"
          autocomplete="off"
          spellcheck={false}
          aria-label="Find a container"
          placeholder="Find container"
          value={search()}
          onInput={(event) => setSearch(event.currentTarget.value)}
          class={cn(
            "h-9.5 rounded-lg border-field-border pl-9",
            isApple ? "pr-9" : "pr-16",
          )}
        />
        <span
          aria-hidden="true"
          class="pointer-events-none absolute inset-y-0 right-2.75 flex items-center"
        >
          {isApple ? "⌘K" : "Ctrl K"}
        </span>
      </div>

      {/* The margin and padding cancel out: they leave room for the chosen
          entry's outline, which scrolling would cut off. */}
      <nav
        aria-label="Containers"
        class="-m-1 flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-1"
      >
        <Show when={props.error}>
          {(error) => <Failure onRetry={() => props.onRetry()}>{error()}</Failure>}
        </Show>
        <Show when={!props.containers && !props.error}>
          <p role="status" class="px-2.5 text-muted-foreground">
            Loading containers…
          </p>
        </Show>
        <Show when={props.containers?.length === 0}>
          <p class="px-2.5 text-muted-foreground">No containers yet</p>
        </Show>
        <Show when={props.containers?.length && groups().length === 0}>
          <p class="px-2.5 text-muted-foreground">No container has that name.</p>
        </Show>
        <For each={groups()}>
          {([host, containers]) => (
            <div
              role="group"
              aria-label={host || "No host name"}
              class="flex flex-col gap-0.5"
            >
              <div class="flex justify-between gap-2 px-2.5 pb-1.5 text-muted-foreground">
                <span class="truncate" title={host}>
                  {host || "No host name"}
                </span>
                <span class="flex-none">
                  {containers.length === 1
                    ? "1 container"
                    : `${containers.length} containers`}
                </span>
              </div>
              <For each={containers}>
                {(c) => (
                  <ContainerLink
                    container={c}
                    range={props.range}
                    current={sameContainer(props.chosen, c)}
                    onChoose={() => props.onChoose(c)}
                  />
                )}
              </For>
            </div>
          )}
        </For>
      </nav>
    </div>
  );
}

/** A real link, so it can also be copied or opened in a new tab. */
function ContainerLink(props: {
  container: Container;
  range: Range;
  current: boolean;
  onChoose: () => void;
}) {
  return (
    <a
      href={addressOf(props.container, props.range)}
      aria-current={props.current ? "page" : undefined}
      title={props.container.container}
      onClick={(event) => {
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        props.onChoose();
      }}
      class={cn(
        "h-9 flex-none truncate rounded-lg px-2.5 leading-9 outline-none focus-visible:ring-2 focus-visible:ring-ring",
        props.current
          ? "bg-background font-medium shadow-[0_0_0_1px_var(--border),0_1px_2px_rgba(27,31,46,.06)]"
          : "hover:bg-rule",
      )}
    >
      {props.container.container}
    </a>
  );
}
