import TriangleAlertIcon from "lucide-solid/icons/triangle-alert";
import { Show } from "solid-js";

import { Button } from "@/components/ui/button/button";
import { cn } from "@/lib/utils";

import type { Connection } from "../connection";
import { pill } from "./message";

/** Says that the hub does not answer, and when the page asks it again. */
export function ConnectionBanner(props: {
  connection: Connection;
  /** The page follows, so it also gets the lines that it misses now. */
  live?: boolean;
}) {
  const next = () => {
    const seconds = props.connection.seconds();
    if (seconds === 0) return "Trying again now.";
    return `Trying again in ${seconds} ${seconds === 1 ? "second" : "seconds"}.`;
  };
  return (
    <Show when={props.connection.lost()}>
      <div
        data-slot="connection-banner"
        class="flex flex-none flex-wrap items-center gap-x-4 gap-y-2 border-b border-lost-border bg-lost px-5 py-2.5 text-lost-foreground max-md:px-4"
      >
        <TriangleAlertIcon aria-hidden="true" class="size-4 flex-none" />
        <span class="min-w-0 flex-1">
          <strong class="font-medium">Can't reach the hub.</strong> {next()}
          {props.live && " Lines stored in the meantime will load when it's back."}
        </span>
        <Button
          variant="outline"
          onClick={() => props.connection.tryNow()}
          class={cn(pill, "h-8.5 px-3.25 max-md:h-11")}
        >
          Try now
        </Button>
      </div>
    </Show>
  );
}

/**
 * Tells a screen reader once that the hub is gone. The banner itself changes every
 * second, and a reader only announces text that changes in a place it already knows.
 */
export function ConnectionStatus(props: { connection: Connection }) {
  return (
    <p role="status" class="sr-only">
      {props.connection.lost()
        ? "Can't reach the hub. The page tries again by itself."
        : ""}
    </p>
  );
}
