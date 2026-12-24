import { batch, createSignal, onCleanup } from "solid-js";

import type { Container } from "./api";
import { LATEST, type Range, rangeQuery, readRange } from "./time";

export const sameContainer = (a: Container | null, b: Container | null) =>
  a === b || (a?.host === b?.host && a?.container === b?.container);

/** What is searched for, and where: in one container, or in all when `where` is null. */
export interface Search {
  text: string;
  where: Container | null;
}

const sameSearch = (a: Search | null, b: Search | null) =>
  a === b ||
  (a !== null && b !== null && a.text === b.text && sameContainer(a.where, b.where));

/**
 * "Around a line" belongs to one container's list. Another container, and a search,
 * show the latest lines instead.
 */
export const carried = (range: Range) => (range.choice === "around" ? LATEST : range);

const containerQuery = (c: Container) => ({
  ...(c.host ? { host: c.host } : {}),
  container: c.container,
});

const addressWith = (query: Record<string, string>) =>
  `/?${new URLSearchParams(query).toString()}`;

/**
 * The address that shows a container, such as
 * /?host=vps-1&container=shop-api&range=15m.
 */
export function addressOf(c: Container, range: Range = LATEST): string {
  return addressWith({ ...containerQuery(c), ...rangeQuery(range) });
}

/**
 * The address that shows a search, such as
 * /?search=timeout&host=vps-1&container=shop-api&range=1h. Without a container it
 * looks in all of them.
 */
export function searchAddress({ text, where }: Search, range: Range = LATEST): string {
  return addressWith({
    search: text,
    ...(where ? containerQuery(where) : {}),
    ...rangeQuery(range),
  });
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
  const name = query.get("container");
  const container = name ? { host: query.get("host") ?? "", container: name } : null;
  const text = query.get("search");
  const range = readRange(query);
  if (text !== null) {
    return {
      container: null,
      search: { text, where: container },
      range: carried(range),
    };
  }
  return { container, search: null, range: container ? range : carried(range) };
}

/** What the page notes on its own entries in the browser's history. */
interface Entry {
  /** The entry before it is the container list, so going back shows it. */
  fromList?: true;
  /** The entry before it is the search at this address, whose result this is. */
  fromSearch?: string;
  /** It stands for the open sheet, so that Back closes the sheet. */
  sheet?: true;
}
const entry = () => (history.state ?? {}) as Entry;

/**
 * The chosen container or the search, and the time range, kept in the page's address,
 * so a reload keeps them. Back returns to the container or search before, as it was
 * left: choosing a range, or changing a search, changes the current entry of the
 * history and adds none.
 */
export function createAddress() {
  const first = read();
  const [container, setContainer] = createSignal(first.container, {
    equals: sameContainer,
  });
  const [search, setSearch] = createSignal<Search | null>(first.search, {
    equals: sameSearch,
  });
  const [range, setRange] = createSignal(first.range);
  /** The address of the search that the shown container is a result of. */
  const [results, setResults] = createSignal(entry().fromSearch);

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
        setSearch(now.search);
        setResults(entry().fromSearch);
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

  /** Adds an entry to the history, and shows what it stands for. */
  const go = (
    state: Entry | null,
    to: string,
    now: { container: Container | null; search: Search | null; range: Range },
  ) => {
    write(() => history.pushState(state, "", to));
    batch(() => {
      setContainer(now.container);
      setSearch(now.search);
      setRange(now.range);
      setResults(state?.fromSearch);
    });
  };
  /** The entry to add is after the container list only when that is shown now. */
  const afterList = (): Entry | null =>
    container() || search() ? null : { fromList: true };

  const chooseContainer = (c: Container) => {
    if (sameContainer(container(), c)) return;
    const to = carried(range());
    go(afterList(), addressOf(c, to), { container: c, search: null, range: to });
  };
  /** Opens an empty search of all containers, in the range that is chosen. */
  const openSearch = () => {
    if (search()) return;
    const [empty, to] = [{ text: "", where: null }, carried(range())];
    go(afterList(), searchAddress(empty, to), {
      container: null,
      search: empty,
      range: to,
    });
  };
  /** Changes what the shown search looks for, or its range. */
  const changeSearch = (to: Search, when: Range) => {
    const address = searchAddress(to, when);
    write(() => history.replaceState(history.state, "", address));
    batch(() => {
      setSearch(to);
      setRange(when);
    });
  };
  const chooseRange = (to: Range) => {
    const shown = search();
    if (shown) return changeSearch(shown, to);
    const address = addressOf(container()!, to);
    write(() => history.replaceState(history.state, "", address));
    setRange(to);
  };
  /** Leaves the search for a result's container, at the result. */
  const goToResult = (c: Container, at: string) => {
    const from = searchAddress(search()!, range());
    // Its entry goes away first, so that Back leads to the results in one step.
    closeSheet?.();
    const to: Range = { choice: "around", at };
    go({ fromSearch: from }, addressOf(c, to), {
      container: c,
      search: null,
      range: to,
    });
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
      setSearch(null);
      setRange(LATEST);
      setResults(undefined);
    });
  };
  /** What the phone's arrow does above a container: to the results, or to the list. */
  const back = () => {
    if (entry().fromSearch) goBack();
    else showContainers();
  };
  /** Says that the sheet is open, and how Back closes it, or that it is closed. */
  const setSheet = (close: (() => void) | undefined) => {
    closeSheet = close;
    matchSheet();
  };
  return {
    container,
    search,
    range,
    results,
    chooseContainer,
    openSearch,
    changeSearch,
    chooseRange,
    goToResult,
    showContainers,
    back,
    setSheet,
  };
}
