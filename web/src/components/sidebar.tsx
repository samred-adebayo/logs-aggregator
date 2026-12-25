import ChevronRightIcon from "lucide-solid/icons/chevron-right";
import LogOutIcon from "lucide-solid/icons/log-out";
import SearchIcon from "lucide-solid/icons/search";
import { createMemo, createSignal, For, type JSX, onCleanup, Show } from "solid-js";

import { Button } from "@/components/ui/button/button";
import { Input } from "@/components/ui/input/input";
import { cn } from "@/lib/utils";

import { addressOf, carried, sameContainer, searchAddress } from "../address";
import type { Container } from "../api";
import type { Range } from "../time";
import { Logo } from "./logo";
import { Failure } from "./message";

const isApple = /Mac|iPhone|iPad/.test(navigator.userAgent);

/** Groups the containers by host, hosts in order and the nameless host last. */
export function byHost(
  containers: Container[],
): [host: string, containers: Container[]][] {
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
  /** The hub gave no answer, and is asked again. */
  waiting: boolean;
  onRetry: () => void;
  /** A container's new errors, or null when they are not known. */
  markOf: (c: Container) => number | null;
  chosen: Container | null;
  /** The chosen time range, which the entries' links keep. */
  range: Range;
  onChoose: (c: Container) => void;
  /** The search is shown. */
  searching: boolean;
  onSearch: () => void;
  /** Undefined when the hub has no password. */
  onLogOut: (() => Promise<void>) | undefined;
  /** On a phone this is a screen of its own, with larger targets. */
  phone: boolean;
  /** The screen of the chosen container is shown instead. */
  hidden: boolean;
  /** The login is in front of the page. */
  locked: boolean;
  /** Shown below the page's name. */
  banner: JSX.Element;
}

export function Sidebar(props: SidebarProps) {
  const [search, setSearch] = createSignal("");
  const groups = createMemo(() => {
    const wanted = search().trim().toLowerCase();
    return new Map(
      byHost(
        (props.containers ?? []).filter((c) =>
          c.container.toLowerCase().includes(wanted),
        ),
      ),
    );
  });
  // The list goes over the names, which stay the same from one answer to the next, so
  // the links stay too, and one with the focus keeps it.
  const hosts = createMemo(() => [...groups().keys()]);

  /** The hub has no lines at all. */
  const isEmpty = () => props.containers?.length === 0;

  let find!: HTMLInputElement;
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key.toLowerCase() !== "k" || !(event.metaKey || event.ctrlKey)) return;
    if (props.hidden || props.locked || isEmpty()) return;
    event.preventDefault();
    find.focus();
    find.select();
  };
  window.addEventListener("keydown", onKeyDown);
  onCleanup(() => window.removeEventListener("keydown", onKeyDown));

  const [leaving, setLeaving] = createSignal(false);
  const [stayed, setStayed] = createSignal<string>();
  const logOut = async () => {
    setLeaving(true);
    setStayed(undefined);
    try {
      await props.onLogOut!();
    } catch (e) {
      setStayed((e as Error).message);
    } finally {
      setLeaving(false);
    }
  };
  const notLoggedOut = () => (
    <Show when={stayed()}>
      {(message) => (
        <div class={props.phone ? "flex-none px-4 pb-4" : "flex-none"}>
          <Failure>{message()}</Failure>
        </div>
      )}
    </Show>
  );

  return (
    <div
      hidden={props.hidden}
      class={cn(
        "flex flex-col",
        props.phone
          ? cn("w-full text-[14px]", isEmpty() ? "flex-none" : "min-h-0 flex-1")
          : "w-65 flex-none gap-4 py-4 pr-3 pl-4",
      )}
    >
      <div
        class={cn(
          "flex flex-none items-center",
          props.phone ? "min-h-17 gap-3 pt-1 pr-2 pl-4" : "min-h-8.5 gap-2.5",
        )}
      >
        <Logo />
        <span
          class={cn(
            "flex-1 font-heading font-medium",
            props.phone ? "text-[18px]" : "text-[15px]",
          )}
        >
          logs-aggregator
        </span>
        <Show when={props.phone && props.onLogOut}>
          <Button
            variant="ghost"
            aria-label="Log out"
            disabled={leaving()}
            onClick={() => void logOut()}
            class="size-11 rounded-lg p-0 hover:bg-rule"
          >
            <LogOutIcon aria-hidden="true" class="size-4.5" />
          </Button>
        </Show>
      </div>

      {props.banner}
      <Show when={props.phone}>{notLoggedOut()}</Show>

      <Show when={!isEmpty()}>
        <a
          href={searchAddress({ text: "", where: null }, carried(props.range))}
          aria-current={props.searching ? "page" : undefined}
          onClick={(event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            event.preventDefault();
            props.onSearch();
          }}
          class={cn(
            "flex flex-none items-center outline-none focus-visible:ring-2 focus-visible:ring-ring",
            props.phone
              ? "mx-4 mb-3 min-h-12 gap-3 rounded-[14px] border border-border bg-background px-3.5 text-[15px] active:bg-page [[data-slot=connection-banner]+&]:mt-4"
              : cn(
                  "h-9 gap-2 rounded-lg px-2.5",
                  props.searching
                    ? "bg-background font-medium shadow-[0_0_0_1px_var(--border),0_1px_2px_rgba(27,31,46,.06)]"
                    : "hover:bg-rule",
                ),
          )}
        >
          <SearchIcon aria-hidden="true" class="size-4 flex-none" />
          Search lines
        </a>
        <div
          class={cn(
            "relative flex-none text-muted-foreground",
            props.phone && "mx-4 mb-4",
          )}
        >
          <Show when={!props.phone}>
            <SearchIcon
              aria-hidden="true"
              class="pointer-events-none absolute top-2.75 left-2.75 size-4"
            />
          </Show>
          <Input
            ref={find}
            type="text"
            autocomplete="off"
            autocapitalize="none"
            spellcheck={false}
            aria-label="Find a container"
            placeholder="Find container"
            value={search()}
            onInput={(event) => setSearch(event.currentTarget.value)}
            class={cn(
              "border-field-border",
              // An iPhone zooms in on a field with text under 16px.
              props.phone
                ? "h-11.5 rounded-[10px] px-3.5 text-[16px]"
                : cn("h-9.5 rounded-lg pl-9", isApple ? "pr-9" : "pr-16"),
            )}
          />
          <Show when={!props.phone}>
            <span
              aria-hidden="true"
              class="pointer-events-none absolute inset-y-0 right-2.75 flex items-center"
            >
              {isApple ? "⌘K" : "Ctrl K"}
            </span>
          </Show>
        </div>
      </Show>

      {/* On a laptop the margin and padding cancel out: they leave room for the chosen
          entry's outline, which scrolling would cut off. */}
      <nav
        aria-label="Containers"
        class={cn(
          "flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto",
          props.phone
            ? "px-4 pb-[max(1.5rem,env(safe-area-inset-bottom))] empty:hidden"
            : "-m-1 p-1",
        )}
      >
        <Show when={props.error}>
          {(error) => <Failure onRetry={() => props.onRetry()}>{error()}</Failure>}
        </Show>
        <Show when={!props.containers && !props.error}>
          <p role="status" class="px-2.5 text-muted-foreground">
            {props.waiting ? "Waiting for the hub…" : "Loading containers…"}
          </p>
        </Show>
        <Show when={isEmpty() && !props.phone}>
          <p class="px-2.5 text-muted-foreground">No containers yet</p>
        </Show>
        <Show when={props.containers?.length && hosts().length === 0}>
          <p
            class={cn(
              "text-muted-foreground",
              props.phone ? cn(card, "flex-none p-3.5") : "px-2.5",
            )}
          >
            No container has that name.
          </p>
        </Show>
        <For each={hosts()}>
          {(host) => {
            const containers = () => groups().get(host) ?? [];
            return (
              <div
                role="group"
                aria-label={host || "No host name"}
                class={cn("flex flex-none flex-col", !props.phone && "gap-0.5")}
              >
                <div
                  class={cn(
                    "flex justify-between gap-2 text-muted-foreground",
                    props.phone ? "px-1 pb-2" : "px-2.5 pb-1.5",
                  )}
                >
                  <span class="truncate" title={host}>
                    {host || "No host name"}
                  </span>
                  <Show when={!props.phone}>
                    <span class="flex-none">
                      {containers().length === 1
                        ? "1 container"
                        : `${containers().length} containers`}
                    </span>
                  </Show>
                </div>
                <div
                  class={
                    props.phone
                      ? cn(card, "divide-y divide-rule overflow-hidden")
                      : "contents"
                  }
                >
                  <For each={containers()}>
                    {(c) => (
                      <ContainerLink
                        container={c}
                        mark={props.markOf(c)}
                        range={carried(props.range)}
                        current={sameContainer(props.chosen, c)}
                        onChoose={() => props.onChoose(c)}
                        phone={props.phone}
                      />
                    )}
                  </For>
                </div>
              </div>
            );
          }}
        </For>
      </nav>

      <Show when={!props.phone && props.onLogOut}>
        {notLoggedOut()}
        <Button
          variant="ghost"
          disabled={leaving()}
          onClick={() => void logOut()}
          class="h-9 flex-none justify-start gap-2 rounded-lg px-2.5 font-normal hover:bg-rule"
        >
          <LogOutIcon aria-hidden="true" />
          Log out
        </Button>
      </Show>
    </div>
  );
}

const card = "rounded-[14px] border border-border bg-background";

/**
 * The new errors of a container, or "?" when they are not known. A screen reader hears it
 * in words, after the container's name.
 */
function Mark(props: { count: number | null }) {
  const words = () => {
    if (props.count === null) return "errors not known yet";
    return props.count === 1 ? "1 new error" : `${props.count} new errors`;
  };
  return (
    <Show when={props.count !== 0}>
      <span
        aria-hidden="true"
        class={cn(
          "flex-none rounded-full px-1.5 text-[12px] leading-5 font-medium",
          props.count === null ? "bg-tag" : "bg-destructive text-white",
        )}
      >
        {props.count === null ? "?" : props.count > 999 ? "999+" : props.count}
      </span>{" "}
      <span class="sr-only">{words()}</span>
    </Show>
  );
}

/** A real link, so it can also be copied or opened in a new tab. */
function ContainerLink(props: {
  container: Container;
  mark: number | null;
  range: Range;
  current: boolean;
  onChoose: () => void;
  phone: boolean;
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
        "flex flex-none items-center outline-none focus-visible:ring-2 focus-visible:ring-ring",
        props.phone
          ? "min-h-13 gap-3 px-3.5 text-[15px] focus-visible:ring-inset active:bg-page"
          : cn(
              "h-9 rounded-lg px-2.5",
              props.current
                ? "bg-background font-medium shadow-[0_0_0_1px_var(--border),0_1px_2px_rgba(27,31,46,.06)]"
                : "hover:bg-rule",
            ),
      )}
    >
      <span class="min-w-0 flex-1 truncate">{props.container.container}</span>
      <Mark count={props.mark} />
      <Show when={props.phone}>
        <ChevronRightIcon
          aria-hidden="true"
          class="size-4.5 flex-none text-muted-foreground"
        />
      </Show>
    </a>
  );
}
