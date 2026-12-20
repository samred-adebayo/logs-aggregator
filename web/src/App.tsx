import { batch, createEffect, createSignal, on, onCleanup, Show } from "solid-js";

import { cn } from "@/lib/utils";

import { createAddress } from "./address";
import { type Container, getContainers, getSession, logOut } from "./api";
import { ConnectionBanner, ConnectionStatus } from "./components/connection-banner";
import { LogView } from "./components/log-view";
import { Login } from "./components/login";
import { Message } from "./components/message";
import { NoLogs } from "./components/no-logs";
import { Sidebar } from "./components/sidebar";
import { type Connection, createConnection } from "./connection";
import { createMinWidth } from "./media";
import { LATEST } from "./time";

/**
 * The logs, and the login in front of them when the hub wants one. Without a login the
 * hub gives out no data, so this only decides what to show.
 */
export function App() {
  const connection = createConnection();
  // Undefined until the hub has said.
  const [hasPassword, setHasPassword] = createSignal<boolean>();
  const [left, setLeft] = createSignal(false);
  const roomy = createMinWidth(760);

  const gone = new AbortController();
  onCleanup(() => gone.abort());
  const askSession = async () => {
    try {
      const session = await connection.run(() => getSession(gone.signal), gone.signal);
      if (gone.signal.aborted) return;
      batch(() => {
        setHasPassword(session.password);
        if (!session.logged_in) connection.lock();
      });
    } catch {
      // The requests for the data fail the same way, and they say so.
      setHasPassword((known) => known ?? false);
    }
  };
  void askSession();

  return (
    <>
      {/* Logging out drops the lines. A login that ran out keeps them, with all that was
          chosen, for after the next one. */}
      <Show when={!left()}>
        <Logs
          connection={connection}
          roomy={roomy()}
          // Nothing shows until it is clear which screen comes first.
          hidden={
            connection.locked() || (hasPassword() === undefined && !connection.lost())
          }
          onLogOut={
            hasPassword()
              ? async () => {
                  await logOut();
                  batch(() => {
                    setLeft(true);
                    connection.lock();
                  });
                }
              : undefined
          }
        />
      </Show>
      <Show when={connection.locked()}>
        <Login
          phone={!roomy()}
          onDone={() =>
            batch(() => {
              setHasPassword(true);
              setLeft(false);
              connection.unlock();
            })
          }
        />
      </Show>
    </>
  );
}

function Logs(props: {
  connection: Connection;
  /** Wide enough for the containers beside the lines. */
  roomy: boolean;
  /** Keeps its place and all that it holds, but can't be seen or used. */
  hidden: boolean;
  /** Undefined when there is no login. */
  onLogOut: (() => Promise<void>) | undefined;
}) {
  const address = createAddress();
  const { container: chosen, range } = address;
  // eslint-disable-next-line solid/reactivity -- App makes it once
  const connection = props.connection;
  // Here, and not in LogView, so that it survives a change of container.
  const [wrap, setWrap] = createSignal(true);
  const [live, setLive] = createSignal(false);
  const goLive = (on: boolean) =>
    batch(() => {
      // A range that has an end gets no new lines.
      if (on && range().end !== undefined) address.chooseRange(LATEST);
      setLive(on);
    });
  createEffect(
    on(range, ({ end }) => {
      if (end !== undefined) setLive(false);
    }),
  );
  const [containers, setContainers] = createSignal<Container[]>();
  const [error, setError] = createSignal<string>();

  // Under 760 px the containers and the lines are two screens, one at a time. All
  // layouts are the same components, so a change of width loads nothing again.
  const phone = () => !props.roomy;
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
    if (connection.locked()) return; // The login has a title of its own.
    const name = chosen()?.container;
    document.title = name ? `${name} · logs-aggregator` : "logs-aggregator";
  });

  return (
    <div
      class={cn(
        // Not `hidden`, which would lose the place in the list.
        props.hidden && "invisible",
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
        onLogOut={props.onLogOut}
        phone={phone()}
        hidden={phone() && chosen() !== null}
        locked={props.hidden}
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
              live={live()}
              onLive={goLive}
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
