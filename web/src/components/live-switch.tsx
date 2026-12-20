import ArrowDownIcon from "lucide-solid/icons/arrow-down";

import { Button } from "@/components/ui/button/button";
import { cn } from "@/lib/utils";

/**
 * `off`; `live`: the hub has answered, and new lines show by themselves; `paused`: they
 * are counted while the reader reads; `lost`: the page is trying to get them back.
 */
export type LiveState = "off" | "live" | "paused" | "lost";

const LOOKS: Record<LiveState, { label: string; button: string; dot: string }> = {
  off: {
    label: "Go live",
    button:
      "bg-background text-foreground hover:bg-table-head shadow-[0_3px_4.5px_-3px_rgba(27,31,46,.12),0_0_0_.75px_rgba(27,31,46,.18)]",
    dot: "bg-live-off",
  },
  live: {
    label: "Live",
    button:
      "bg-brand text-brand-foreground hover:bg-brand/90 hover:text-brand-foreground shadow-[0_1px_2px_rgba(20,31,87,.3)]",
    dot: "bg-brand-foreground",
  },
  paused: {
    label: "Paused",
    button: "bg-chosen text-foreground hover:bg-chosen shadow-[0_0_0_1px_var(--brand)]",
    dot: "bg-brand",
  },
  lost: {
    label: "Reconnecting",
    button:
      "bg-page text-segment hover:bg-page hover:text-segment shadow-[0_0_0_1px_var(--field-border)]",
    dot: "bg-live-lost",
  },
};

/** Switches following on and off, and says how it goes. */
export function LiveSwitch(props: {
  ref: (button: HTMLButtonElement) => void;
  state: LiveState;
  onClick: () => void;
  phone?: boolean;
}) {
  return (
    <Button
      ref={(button: HTMLButtonElement) => props.ref(button)}
      variant="ghost"
      role="switch"
      aria-checked={props.state !== "off"}
      onClick={() => props.onClick()}
      class={cn(
        "gap-2 border-0 font-medium",
        props.phone
          ? "h-11.5 min-w-0 flex-1 rounded-[10px] px-2 text-[14px]"
          : "h-9 flex-none rounded-lg px-3.25",
        LOOKS[props.state].button,
      )}
    >
      <span
        aria-hidden="true"
        class={cn("size-2 flex-none rounded-full", LOOKS[props.state].dot)}
      />
      {LOOKS[props.state].label}
    </Button>
  );
}

/** Under the list while it is paused: what has arrived, and the way back to it. */
export function NewLines(props: {
  /** Undefined when they can't be counted, because some were missed. */
  count: number | undefined;
  onClick: () => void;
}) {
  const text = () => {
    if (props.count === undefined) return "Show the newest lines";
    return `${props.count.toLocaleString("en")} new ${props.count === 1 ? "line" : "lines"}`;
  };
  return (
    <div class="flex flex-none justify-center px-5 pt-2 pb-3">
      <Button
        variant="brand"
        onClick={() => props.onClick()}
        class="h-9 gap-2 rounded-full border-0 px-4 font-medium shadow-[0_6px_16px_-4px_rgba(20,31,87,.35)] max-md:h-11"
      >
        <ArrowDownIcon aria-hidden="true" class="size-4" />
        {text()}
      </Button>
    </div>
  );
}
