import { batch, createEffect, createSignal, on, onCleanup, Show } from "solid-js";

import { cn } from "@/lib/utils";

import { createAddress } from "./address";
import { type Container, getContainers, getSession, logOut, type Session } from "./api";
import { ConnectionBanner, ConnectionStatus } from "./components/connection-banner";
import { LogView } from "./components/log-view";
import { Login } from "./components/login";
import { Message } from "./components/message";
import { NoLogs } from "./components/no-logs";
import { SearchView } from "./components/search-view";
import { Sidebar } from "./components/sidebar";
import { type Connection, createConnection } from "./connection";
import { createMarks } from "./marks";
import { createMinWidth } from "./media";
import { createSearch } from "./search";
import { LATEST, withErrors } from "./time";

/**
 * The logs, and the login in front of them when the hub wants one. Without a login the
 * hub gives out no data, so this only decides what to show.
 */
export function App() {
  const connection = createConnection();
  // Undefined until the hub has said.
  const [hasPassword, setHasPassword] = createSignal<boolean>();
  const [left, setLeft] = createSignal(false);
  // The browser keeps a page that was left, and shows it again as it was on Back.
  const [covered, setCovered] = createSignal(false);
  /** Counts the logins here, so that an answer from before one is not believed. */
  let logins = 0;
  /** Whether this browser was logged in, as far as the page knows. */
  let wasIn = false;
  /** Whether the hub has said if there is a password. */
  let sure = false;
  const roomy = createMinWidth(760);

  const gone = new AbortController();
  onCleanup(() => gone.abort());
  const askSession = async () => {
    try {
      const session = await connection.run(() => getSession(gone.signal), gone.signal);
      if (gone.signal.aborted) return;
      batch(() => {
        sure = true;
        setHasPassword(session.password);
        if (session.logged_in) wasIn = true;
        else connection.lock();
      });
    } catch {
      // The requests for the data fail the same way, and they say so. There may be a
      // password, so “Log out” shows.
      wasIn = true;
      setHasPassword((known) => known ?? true);
    }
  };
  void askSession();

  /** The hub says that this browser is no longer logged in. */
  const noLongerIn = (session: Session) =>
    batch(() => {
      // Logged out, perhaps in another tab: nobody may find the lines here. A login that
      // ran out keeps them for after the next one.
      if (!session.expired) setLeft(true);
      connection.lock();
    });
  /** Asks once whether this browser is still logged in. No answer changes nothing. */
  const askAgain = async () => {
    if (!hasPassword() || !wasIn || left()) return;
    const before = logins;
    const session = await getSession(gone.signal).catch(() => undefined);
    if (session && !session.logged_in && before === logins && !gone.signal.aborted) {
      noLongerIn(session);
    }
  };
  createEffect(
    on(connection.locked, (locked) => {
      if (locked) void askAgain();
    }),
  );
  const onVisible = () => {
    if (!document.hidden) void askAgain();
  };
  document.addEventListener("visibilitychange", onVisible);

  const onPageHide = (event: PageTransitionEvent) => {
    if (event.persisted && hasPassword() !== false) setCovered(true);
  };
  const onPageShow = async (event: PageTransitionEvent) => {
    if (!event.persisted || !covered()) return;
    const session = await getSession(gone.signal).catch(() => undefined);
    batch(() => {
      if (!session) {
        // Nobody can say whether the lines may be seen. Start again without them.
        remount((n) => n + 1);
      } else if (!session.logged_in) noLongerIn(session);
      setCovered(false);
    });
  };
  const [mounts, remount] = createSignal(1);
  const onShow = (event: PageTransitionEvent) => void onPageShow(event);
  window.addEventListener("pagehide", onPageHide);
  window.addEventListener("pageshow", onShow);
  onCleanup(() => {
    document.removeEventListener("visibilitychange", onVisible);
    window.removeEventListener("pagehide", onPageHide);
    window.removeEventListener("pageshow", onShow);
  });

  const endLogin = async () => {
    const failed = await logOut().then(
      () => undefined,
      (error: Error) => error,
    );
    // The answer may have been lost, and not the request. And “Log out” also shows when
    // the hub has not said whether there is a password.
    if (failed || !sure) {
      const session = await getSession(gone.signal).catch(() => undefined);
      if (session && !session.password) {
        setHasPassword(false);
        return;
      }
      if (failed && !session) {
        throw new Error(
          "The hub did not answer, so you may still be logged in. Try again.",
        );
      }
      if (failed && session?.logged_in) {
        throw new Error(`You are still logged in. ${failed.message}`);
      }
    }
    batch(() => {
      setLeft(true);
      connection.lock();
    });
  };

  return (
    <>
      {/* Logging out drops the lines. A login that ran out keeps them, with all that was
          chosen, for after the next one. */}
      <Show when={!left() && mounts()} keyed>
        <Logs
          connection={connection}
          roomy={roomy()}
          // Nothing shows until it is clear which screen comes first.
          hidden={
            connection.locked() ||
            covered() ||
            (hasPassword() === undefined && !connection.lost())
          }
          onLogOut={hasPassword() ? endLogin : undefined}
        />
      </Show>
      <Show when={connection.locked()}>
        <Login
          phone={!roomy()}
          onDone={() =>
            batch(() => {
              logins++;
              wasIn = sure = true;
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
      // Neither a range that has an end nor the lines around one get new lines.
      const { choice, end, onlyErrors } = range();
      if (on && (end !== undefined || choice === "around")) {
        address.chooseRange(withErrors(LATEST, onlyErrors));
      }
      setLive(on);
    });
  createEffect(
    on(range, ({ choice, end }) => {
      if (end !== undefined || choice === "around") setLive(false);
    }),
  );
  // Here, so that the results outlive the screen that shows them.
  const results = createSearch(connection);
  createEffect(
    on([address.search, range], ([search, when]) => {
      if (search) results.ask(search, when);
    }),
  );
  /** The reader just opened the search, so its field is to take the focus. */
  const [toField, setToField] = createSignal(false);
  const openSearch = () => {
    address.openSearch();
    setToField(true);
  };
  const [containers, setContainers] = createSignal<Container[]>();
  const [error, setError] = createSignal<string>();

  // Under 760 px the containers are one screen, and the lines or the search another. All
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

  /**
   * Takes over the containers that came with the error counts, when they are others. It
   * keeps the objects that are there, so their links stay, and an empty answer does not
   * empty the list.
   */
  const update = (named: Container[]) => {
    const list = containers();
    if (!list || named.length === 0) return;
    const keyOf = (c: Container) => JSON.stringify([c.host, c.container]);
    const known = new Map(list.map((c) => [keyOf(c), c]));
    const next = named.map((c) => known.get(keyOf(c)) ?? c);
    if (next.length !== list.length || next.some((c, i) => c !== list[i])) {
      setContainers(next);
    }
  };
  const marks = createMarks({
    containers,
    away: () => props.hidden || connection.locked() || connection.lost(),
    chosen,
    range,
    live,
    onContainers: update,
  });

  createEffect(() => {
    if (connection.locked()) return; // The login has a title of its own.
    const name = address.search() ? "Search" : chosen()?.container;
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
        markOf={marks.of}
        chosen={chosen()}
        range={range()}
        onChoose={address.chooseContainer}
        searching={address.search() !== null}
        onSearch={openSearch}
        onLogOut={props.onLogOut}
        phone={phone()}
        hidden={phone() && (chosen() !== null || address.search() !== null)}
        locked={props.hidden}
        banner={
          <Show when={phone()}>
            <ConnectionBanner connection={connection} />
          </Show>
        }
      />
      <main
        hidden={phone() && chosen() === null && !address.search() && !noLogs()}
        class={cn(
          "relative flex min-w-0 flex-1 flex-col overflow-hidden bg-background",
          phone()
            ? "min-h-0"
            : "my-2 mr-2 rounded-2xl border border-border shadow-[0_1px_3px_rgba(27,31,46,.05)]",
        )}
      >
        <Show
          when={!noLogs() && address.search()}
          fallback={
            <>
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
                    results={address.results()}
                    onBack={address.back}
                    onSheet={address.setSheet}
                  />
                )}
              </Show>
            </>
          }
        >
          {(search) => (
            <SearchView
              results={results}
              search={search()}
              range={range()}
              containers={containers()}
              onSearch={address.changeSearch}
              onResult={({ host, container, cursor }) =>
                address.goToResult({ host, container }, cursor)
              }
              wrap={wrap()}
              onWrap={setWrap}
              connection={connection}
              phone={phone()}
              onBack={address.showContainers}
              onSheet={address.setSheet}
              toField={toField()}
              onFocused={() => setToField(false)}
            />
          )}
        </Show>
      </main>
    </div>
  );
}
