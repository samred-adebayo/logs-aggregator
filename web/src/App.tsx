import { createEffect, createSignal, onCleanup, Show } from "solid-js";

import { createAddress } from "./address";
import { type Container, getContainers } from "./api";
import { LogView } from "./components/log-view";
import { Message } from "./components/message";
import { Sidebar } from "./components/sidebar";

export function App() {
  const { container: chosen, range, chooseContainer, chooseRange } = createAddress();
  // Here, and not in LogView, so that it survives a change of container.
  const [wrap, setWrap] = createSignal(true);
  const [containers, setContainers] = createSignal<Container[]>();
  const [error, setError] = createSignal<string>();

  const gone = new AbortController();
  onCleanup(() => gone.abort());
  const load = async () => {
    setError(undefined);
    try {
      const list = await getContainers(gone.signal);
      if (!gone.signal.aborted) setContainers(list);
    } catch (e) {
      if (!gone.signal.aborted) setError((e as Error).message);
    }
  };
  void load();

  createEffect(() => {
    const name = chosen()?.container;
    document.title = name ? `${name} · logs-aggregator` : "logs-aggregator";
  });

  return (
    <div class="flex h-screen min-h-150 overflow-hidden">
      <Sidebar
        containers={containers()}
        error={error()}
        onRetry={load}
        chosen={chosen()}
        range={range()}
        onChoose={chooseContainer}
      />
      <main class="relative my-2 mr-2 flex min-w-0 flex-1 flex-col overflow-hidden rounded-2xl border border-border bg-background shadow-[0_1px_3px_rgba(27,31,46,.05)]">
        {/* Keyed: each choice gets a view of its own, so nothing that belongs to
            one container, such as a late answer, can show up under another. */}
        <Show
          when={chosen()}
          keyed
          fallback={
            <Show when={containers()}>
              {(list) => (
                <Show
                  when={list().length > 0}
                  fallback={
                    <Message title="No logs yet">
                      The hub is running, but no agent has sent it a line.
                    </Message>
                  }
                >
                  <Message title="Choose a container">
                    Its newest lines will show here.
                  </Message>
                </Show>
              )}
            </Show>
          }
        >
          {(container) => (
            <LogView
              container={container}
              range={range()}
              onRange={chooseRange}
              wrap={wrap()}
              onWrap={setWrap}
            />
          )}
        </Show>
      </main>
    </div>
  );
}
