import { batch, createSignal, onCleanup } from "solid-js";

import type { Container } from "./api";
import { LATEST, type Range, rangeQuery, readRange } from "./time";

export const sameContainer = (a: Container | null, b: Container | null) =>
  a === b || (a?.host === b?.host && a?.container === b?.container);

/**
 * The address that shows a container, such as
 * /?host=vps-1&container=shop-api&range=15m.
 */
export function addressOf(c: Container, range: Range = LATEST): string {
  const query = new URLSearchParams({
    ...(c.host ? { host: c.host } : {}),
    container: c.container,
    ...rangeQuery(range),
  });
  return `/?${query.toString()}`;
}

/**
 * Whether what this page sends can be read on the way: it came over plain HTTP, and not
 * from this machine. The same names as in `isLoopbackHost` of the hub.
 */
export const isExposed = ({
  protocol,
  hostname,
}: {
  protocol: string;
  hostname: string;
}) =>
  protocol !== "https:" &&
  hostname !== "localhost" &&
  hostname !== "[::1]" &&
  !/^127(\.\d+){3}$/.test(hostname);

/** The address with no container. On a phone it is the container list. */
export const LIST_ADDRESS = "/";

function read() {
  const query = new URLSearchParams(location.search);
  const container = query.get("container");
  return {
    container: container ? { host: query.get("host") ?? "", container } : null,
    range: readRange(query),
  };
}

/** What the page notes on its own entries in the browser's history. */
interface Entry {
  /** The entry before it has no container, so going back shows the list. */
  fromList?: true;
  /** It stands for the open sheet, so that Back closes the sheet. */
  sheet?: true;
}
const entry = () => (history.state ?? {}) as Entry;

/**
 * The chosen container and time range, kept in the page's address, so a reload keeps
 * them. Back returns to the container before, as it was left: choosing a range
 * changes the current entry of the history and adds none.
 */
export function createAddress() {
  const first = read();
  const [container, setContainer] = createSignal(first.container, {
    equals: sameContainer,
  });
  const [range, setRange] = createSignal(first.range);

  // `history.back()` takes effect a moment later. Until then a change to the history
  // waits, or it would land on the entry that is being left.
  let leaving = false;
  const writes: (() => void)[] = [];
  const goBack = () => {
    if (leaving) return;
    leaving = true;
    history.back();
  };
  const write = (change: () => void) => {
    if (leaving) writes.push(change);
    else change();
  };

  /** Closes the sheet. Only set while the sheet is open. */
  let closeSheet: (() => void) | undefined;
  /** Gives the sheet an entry of its own for as long as it is open. */
  const matchSheet = () => {
    if (leaving || !closeSheet === !entry().sheet) return;
    if (closeSheet) history.pushState({ sheet: true } satisfies Entry, "");
    else goBack();
  };
  // A reload keeps the sheet's entry, but not the sheet.
  matchSheet();

  const onPopState = () => {
    const ours = leaving;
    leaving = false;
    const waited = writes.splice(0);
    if (waited.length > 0) {
      for (const change of waited) change();
    } else {
      const now = read();
      batch(() => {
        setContainer(now.container);
        // The same choice keeps the start that it was given when it was chosen.
        const same =
          JSON.stringify(rangeQuery(now.range)) === JSON.stringify(rangeQuery(range()));
        if (!same) setRange(now.range);
      });
    }
    // The reader pressed Back with the sheet open.
    if (!ours && !entry().sheet) closeSheet?.();
    matchSheet();
  };
  window.addEventListener("popstate", onPopState);
  onCleanup(() => window.removeEventListener("popstate", onPopState));

  const chooseContainer = (c: Container) => {
    if (sameContainer(container(), c)) return;
    const state: Entry | null = container() ? null : { fromList: true };
    const to = addressOf(c, range());
    write(() => history.pushState(state, "", to));
    setContainer(c);
  };
  const chooseRange = (to: Range) => {
    const address = addressOf(container()!, to);
    write(() => history.replaceState(history.state, "", address));
    setRange(to);
  };
  /** Returns to the container list, also when the page was opened at a container. */
  const showContainers = () => {
    if (leaving) return;
    if (entry().fromList) {
      goBack();
      return;
    }
    history.replaceState(null, "", LIST_ADDRESS);
    batch(() => {
      setContainer(null);
      setRange(LATEST);
    });
  };
  /** Says that the sheet is open, and how Back closes it, or that it is closed. */
  const setSheet = (close: (() => void) | undefined) => {
    closeSheet = close;
    matchSheet();
  };
  return { container, range, chooseContainer, chooseRange, showContainers, setSheet };
}
