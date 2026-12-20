import { createSignal, onCleanup, onMount, Show } from "solid-js";

import { Button } from "@/components/ui/button/button";
import { Input } from "@/components/ui/input/input";
import { cn } from "@/lib/utils";

import { isExposed } from "../address";
import { logIn, NoAnswerError, TooManyTriesError, WrongPasswordError } from "../api";
import { Logo } from "./logo";

const FIELD = "password";
/** The password field while the login shows, for what has the focus and gives it up. */
export const loginField = () => document.getElementById(FIELD);

/** Asks for the hub's password, in front of everything else. */
export function Login(props: { phone: boolean; onDone: () => void }) {
  /** Then a password would cross the network for anyone on the way to read. */
  const exposed = isExposed(location);
  const [busy, setBusy] = createSignal(false);
  const [wrong, setWrong] = createSignal(false);
  const [error, setError] = createSignal<string>();
  /** Seconds until the hub looks at a password again, as it said and as they go by. */
  const [wait, setWait] = createSignal(0);
  const [left, setLeft] = createSignal(0);

  let field!: HTMLInputElement;
  let clock: ReturnType<typeof setInterval> | undefined;
  const startWait = (seconds: number) => {
    clearInterval(clock);
    // By the time of day: browsers slow down the timers of a tab in the background.
    const due = Date.now() + seconds * 1000;
    setWait(seconds);
    setLeft(seconds);
    clock = setInterval(() => {
      setLeft(Math.max(0, Math.ceil((due - Date.now()) / 1000)));
      if (left() === 0) clearInterval(clock);
    }, 1000);
  };

  const gone = new AbortController();
  // Where the focus was in the page behind this, and goes again.
  const before = document.activeElement;
  onMount(() => {
    document.title = "Log in · logs-aggregator";
    field.focus();
  });
  onCleanup(() => {
    gone.abort();
    clearInterval(clock);
    queueMicrotask(() => {
      if (before instanceof HTMLElement && before.isConnected) before.focus();
    });
  });

  const submit = async (event: SubmitEvent) => {
    // The security policy refuses a form that the browser sends itself.
    event.preventDefault();
    if (exposed || busy() || left() > 0) return;
    setBusy(true);
    setWrong(false);
    setError(undefined);
    try {
      await logIn(field.value, gone.signal);
      if (!gone.signal.aborted) props.onDone();
    } catch (e) {
      if (gone.signal.aborted) return;
      if (e instanceof WrongPasswordError) setWrong(true);
      else if (e instanceof TooManyTriesError) startWait(e.seconds);
      else if (e instanceof NoAnswerError) {
        setError("Can't reach the hub. Try again in a moment.");
      } else setError((e as Error).message);
      setBusy(false);
      field.focus();
      field.select();
    }
  };

  const note = "login-note";
  return (
    <main
      class={cn(
        "fixed inset-0 z-50 flex overflow-y-auto bg-page text-[14px] leading-normal",
        props.phone ? "px-6 pb-24" : "p-6",
      )}
    >
      {/* Its margins center it, and let the page scroll when it doesn't fit. POST, so
          that the password could never end up in an address. */}
      <form
        method="post"
        onSubmit={(event) => void submit(event)}
        class={cn(
          "m-auto flex w-full flex-col",
          props.phone
            ? "gap-7"
            : "max-w-95 gap-6 rounded-2xl border border-border bg-background p-8 shadow-[0_1px_3px_rgba(27,31,46,.05)]",
        )}
      >
        <div class="flex items-center gap-3">
          <Logo />
          <h1
            class={cn(
              "font-heading font-medium",
              props.phone ? "text-[20px]" : "text-[18px]",
            )}
          >
            logs-aggregator
          </h1>
        </div>
        {/* For password managers, which store a name with each password. */}
        <input
          type="text"
          name="username"
          autocomplete="username"
          value="logs-aggregator"
          readOnly
          hidden
        />
        <div class="flex flex-col gap-2">
          <label for={FIELD} class="font-medium">
            Password
          </label>
          <Input
            ref={field}
            id={FIELD}
            name="password"
            type="password"
            autocomplete="current-password"
            required
            disabled={exposed}
            aria-invalid={wrong()}
            aria-describedby={note}
            onInput={() => setWrong(false)}
            class={cn(
              "border-field-border bg-background aria-invalid:border-wrong aria-invalid:ring-wrong/20",
              // An iPhone zooms in on a field with text under 16px.
              props.phone
                ? "h-12 rounded-[10px] px-3.5 text-[16px]"
                : "h-11 rounded-lg px-3 text-[14px]",
            )}
          />
          <div id={note} role="alert" class="text-wrong empty:hidden">
            <Show when={exposed}>
              <p>
                This page came over plain http://, so others on the way could read your
                password. Open its https:// address to log in.
              </p>
            </Show>
            <Show when={wrong()}>
              <p>Wrong password. Try again.</p>
            </Show>
            <Show when={left() > 0}>
              {/* A screen reader says it once, and not every second. */}
              <p class="sr-only">Too many wrong tries. Wait {wait()} seconds.</p>
              <p aria-hidden="true">
                Too many wrong tries. Wait {left()} {left() === 1 ? "second" : "seconds"}.
              </p>
            </Show>
            <Show when={error()}>
              <p class="wrap-anywhere">{error()}</p>
            </Show>
          </div>
        </div>
        <Button
          type="submit"
          variant="brand"
          loading={busy()}
          disabled={exposed || left() > 0}
          class={cn(
            "border-0 text-[14px]",
            props.phone ? "h-12 rounded-[10px]" : "h-11 rounded-lg",
          )}
        >
          Log in
        </Button>
      </form>
    </main>
  );
}
