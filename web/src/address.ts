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

function read() {
  const query = new URLSearchParams(location.search);
  const container = query.get("container");
  return {
    container: container ? { host: query.get("host") ?? "", container } : null,
    range: readRange(query),
  };
}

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

  const onPopState = () => {
    const now = read();
    batch(() => {
      setContainer(now.container);
      // The same choice keeps the start that it was given when it was chosen.
      const same =
        JSON.stringify(rangeQuery(now.range)) === JSON.stringify(rangeQuery(range()));
      if (!same) setRange(now.range);
    });
  };
  window.addEventListener("popstate", onPopState);
  onCleanup(() => window.removeEventListener("popstate", onPopState));

  const chooseContainer = (c: Container) => {
    if (sameContainer(container(), c)) return;
    history.pushState(null, "", addressOf(c, range()));
    setContainer(c);
  };
  const chooseRange = (to: Range) => {
    history.replaceState(null, "", addressOf(container()!, to));
    setRange(to);
  };
  return { container, range, chooseContainer, chooseRange };
}
