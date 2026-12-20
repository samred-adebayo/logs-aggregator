import { createSignal, onCleanup } from "solid-js";

/** Whether the window is at least this many pixels wide, also after a resize. */
export function createMinWidth(width: number) {
  const query = window.matchMedia(`(min-width: ${width}px)`);
  const [matches, setMatches] = createSignal(query.matches);
  const onChange = () => setMatches(query.matches);
  query.addEventListener("change", onChange);
  onCleanup(() => query.removeEventListener("change", onChange));
  return matches;
}
