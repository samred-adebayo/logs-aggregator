import type { JSX } from "solid-js";

import { Alert, AlertAction, AlertTitle } from "@/components/ui/alert/alert";
import { Button } from "@/components/ui/button/button";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty/empty";

/** A plain message in place of the lines, when there are none to show. */
export function Message(props: { title: string; children: JSX.Element }) {
  return (
    <Empty class="flex-1">
      <EmptyHeader>
        <EmptyTitle role="heading" aria-level="1" class="font-heading text-[22px]">
          {props.title}
        </EmptyTitle>
        <EmptyDescription>{props.children}</EmptyDescription>
      </EmptyHeader>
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
