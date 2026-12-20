import { type JSX, onCleanup, onMount } from "solid-js";

const EVERY = 5000;

/**
 * Shown while the hub has no lines at all: how to connect an agent. It asks again every
 * 5 seconds, but not while the tab is out of sight.
 */
export function NoLogs(props: { onAsk: () => void }) {
  onMount(() => {
    let timer: ReturnType<typeof setInterval> | undefined;
    const start = () => {
      clearInterval(timer);
      timer = document.hidden ? undefined : setInterval(() => props.onAsk(), EVERY);
    };
    const onVisible = () => {
      start();
      if (!document.hidden) props.onAsk();
    };
    start();
    document.addEventListener("visibilitychange", onVisible);
    onCleanup(() => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    });
  });

  return (
    // The margins of the inner box center it, and let it scroll when it doesn't fit.
    <div class="flex min-h-0 flex-1 overflow-y-auto px-6 py-12 max-md:px-4 max-md:py-6">
      <div class="m-auto flex w-full max-w-160 flex-col gap-7">
        <div>
          <h1 class="font-heading text-[26px] leading-tight font-medium tracking-[-0.02em]">
            No logs yet
          </h1>
          <p class="mt-2 text-pretty text-muted-foreground">
            The hub is running, but no agent has sent it a line. Start an agent on the
            server whose containers you want to see.
          </p>
        </div>
        <Step title="1. Make a token, on the hub's machine">
          <Command>{"hub token -tls-file hub.pem > token"}</Command>
          <p class="text-pretty text-muted-foreground">
            It works once, for one hour. Copy the file to the server.
          </p>
          <p class="text-pretty text-muted-foreground">
            The hub must be running with <Code>-tls-file hub.pem</Code>, and with{" "}
            <Code>-addr 0.0.0.0:7070</Code> if the server is another machine. Run this
            command in the hub's folder.
          </p>
        </Step>
        <Step title="2. Start the agent, on the server">
          <Command>
            agent -hub [HUB ADDRESS]:7070 -key-file agent.key -token-file token
          </Command>
        </Step>
        <p class="flex items-center gap-2.5 border-t border-rule pt-5">
          <span aria-hidden="true" class="size-2 flex-none rounded-full bg-brand" />
          Waiting for the first line. This page updates by itself.
        </p>
      </div>
    </div>
  );
}

function Step(props: { title: string; children: JSX.Element }) {
  return (
    <section class="flex flex-col gap-2">
      <h2 class="text-[14px] font-medium">{props.title}</h2>
      {props.children}
    </section>
  );
}

function Command(props: { children: string }) {
  return (
    <pre class="rounded-lg border border-border bg-page px-3.5 py-3 wrap-anywhere whitespace-pre-wrap [font-variant-ligatures:none]">
      {props.children}
    </pre>
  );
}

function Code(props: { children: string }) {
  return (
    <code class="text-foreground [font-variant-ligatures:none]">{props.children}</code>
  );
}
