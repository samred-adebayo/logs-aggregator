import type { JSX } from "solid-js";

import { Alert, AlertAction, AlertTitle } from "@/components/ui/alert/alert";
import { Button } from "@/components/ui/button/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty/empty";
import { cn } from "@/lib/utils";

/** The design's button: white, with a soft shadow in place of a border. */
export const pill =
  "rounded-lg border-0 bg-background text-foreground shadow-[0_3px_4.5px_-3px_rgba(27,31,46,.12),0_0_0_.75px_rgba(27,31,46,.18)] hover:bg-table-head";

/** A plain message in place of the lines, when there are none to show. */
export function Message(props: {
  title: string;
  /** Under the name of a container, which is the page's title then. */
  under?: boolean;
  children: JSX.Element;
  action?: JSX.Element;
}) {
  return (
    <Empty class="min-h-0 flex-1 gap-4 overflow-y-auto px-6 py-12">
      <EmptyHeader class={props.under ? "max-w-[52ch] gap-4" : undefined}>
        <EmptyTitle
          role="heading"
          aria-level={props.under ? "2" : "1"}
          class={cn("font-heading", props.under ? "text-[18px]" : "text-[22px]")}
        >
          {props.title}
        </EmptyTitle>
        <EmptyDescription class="leading-normal text-pretty">
          {props.children}
        </EmptyDescription>
      </EmptyHeader>
      {props.action}
    </Empty>
  );
}

/** Says what failed. With `onRetry` it offers to try again. */
export function Failure(props: { children: JSX.Element; onRetry?: () => void }) {
  return (
    <Alert variant="destructive" class="gap-y-0">
      <AlertTitle class="min-w-0 self-center leading-normal font-normal wrap-anywhere">
        {props.children}
      </AlertTitle>
      {props.onRetry && (
        <AlertAction>
          <Button variant="outline" size="sm" onClick={() => props.onRetry?.()}>
            Try again
          </Button>
        </AlertAction>
      )}
    </Alert>
  );
}
