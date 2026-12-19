import { createSignal, onCleanup } from "solid-js";

import type { Container } from "./api";

export const sameContainer = (a: Container | null, b: Container | null) =>
  a === b || (a?.host === b?.host && a?.container === b?.container);

/** The address that shows a container, such as /?host=vps-1&container=shop-api. */
export function addressOf(c: Container): string {
  const query = new URLSearchParams({
    ...(c.host ? { host: c.host } : {}),
    container: c.container,
  });
  return `/?${query.toString()}`;
}

function read(): Container | null {
  const query = new URLSearchParams(location.search);
  const container = query.get("container");
  return container ? { host: query.get("host") ?? "", container } : null;
}

/**
 * The chosen container, kept in the page's address, so a reload keeps it and the
 * browser's Back button returns to the one before.
 */
export function createChosenContainer() {
  const [chosen, setChosen] = createSignal(read(), { equals: sameContainer });
  const onPopState = () => setChosen(read());
  window.addEventListener("popstate", onPopState);
  onCleanup(() => window.removeEventListener("popstate", onPopState));

  const choose = (c: Container) => {
    if (sameContainer(chosen(), c)) return;
    history.pushState(null, "", addressOf(c));
    setChosen(c);
  };
  return [chosen, choose] as const;
}
