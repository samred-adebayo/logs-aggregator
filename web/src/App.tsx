import { createEffect, createSignal, onCleanup, Show } from "solid-js";

import { cn } from "@/lib/utils";

import { createAddress } from "./address";
import { type Container, getContainers } from "./api";
import { ConnectionBanner, ConnectionStatus } from "./components/connection-banner";
import { LogView } from "./components/log-view";
import { Message } from "./components/message";
import { NoLogs } from "./components/no-logs";
import { Sidebar } from "./components/sidebar";
import { createConnection } from "./connection";
import { createMinWidth } from "./media";

export function App() {
  const address = createAddress();
  const { container: chosen, range } = address;
  const connection = createConnection();
  // Here, and not in LogView, so that it survives a change of container.
  const [wrap, setWrap] = createSignal(true);
  const [containers, setContainers] = createSignal<Container[]>();
  const [error, setError] = createSignal<string>();

  // Under 760 px the containers and the lines are two screens, one at a time. All
  // layouts are the same components, so a change of width loads nothing again.
  const roomy = createMinWidth(760);
  const phone = () => !roomy();
  const noLogs = () => containers()?.length === 0;

  const gone = new AbortController();
  onCleanup(() => gone.abort());
  let loading = false;
  const load = async () => {
    if (loading) return;
    loading = true;
    setError(undefined);
    try {
      const list = await connection.run(() => getContainers(gone.signal), gone.signal);
      if (!gone.signal.aborted) setContainers(list);
    } catch (e) {
      if (!gone.signal.aborted) setError((e as Error).message);
    } finally {
      loading = false;
    }
  };
  void load();

  createEffect(() => {
    const name = chosen()?.container;
    document.title = name ? `${name} · logs-aggregator` : "logs-aggregator";
  });

  return (
    <div
      class={cn(
        "flex overflow-hidden pr-[env(safe-area-inset-right)] pl-[env(safe-area-inset-left)]",
        // `dvh` is the height that the phone's own bars leave.
        phone() ? "h-dvh flex-col" : "h-screen min-h-150",
      )}
    >
      <ConnectionStatus connection={connection} />
      <Sidebar
        containers={containers()}
        error={error()}
        waiting={connection.lost()}
        onRetry={load}
        chosen={chosen()}
        range={range()}
        onChoose={address.chooseContainer}
        phone={phone()}
        hidden={phone() && chosen() !== null}
        banner={
          <Show when={phone()}>
            <ConnectionBanner connection={connection} />
          </Show>
        }
      />
      <main
        hidden={phone() && chosen() === null && !noLogs()}
        class={cn(
          "relative flex min-w-0 flex-1 flex-col overflow-hidden bg-background",
          phone()
            ? "min-h-0"
            : "my-2 mr-2 rounded-2xl border border-border shadow-[0_1px_3px_rgba(27,31,46,.05)]",
        )}
      >
        {/* Keyed: each choice gets a view of its own, so nothing that belongs to
            one container, such as a late answer, can show up under another. */}
        <Show
          when={chosen()}
          keyed
          fallback={
            <>
              <Show when={!phone()}>
                <ConnectionBanner connection={connection} />
              </Show>
              <Show when={containers()}>
                <Show
                  when={noLogs()}
                  fallback={
                    <Message title="Choose a container">
                      Its newest lines will show here.
                    </Message>
                  }
                >
                  <NoLogs onAsk={load} />
                </Show>
              </Show>
            </>
          }
        >
          {(container) => (
            <LogView
              container={container}
              range={range()}
              onRange={address.chooseRange}
              wrap={wrap()}
              onWrap={setWrap}
              connection={connection}
              phone={phone()}
              onBack={address.showContainers}
              onSheet={address.setSheet}
            />
          )}
        </Show>
      </main>
    </div>
  );
}
