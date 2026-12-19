import { Checkbox as CheckboxPrimitive } from "@ark-ui/solid/checkbox";
import type {
  CheckboxCheckedState,
  CheckboxControlProps,
  CheckboxGroupProps,
  CheckboxHiddenInputProps,
  CheckboxIndicatorProps,
  CheckboxLabelProps,
} from "@ark-ui/solid/checkbox";
import CheckIcon from "lucide-solid/icons/check";
import MinusIcon from "lucide-solid/icons/minus";
import { type ComponentProps, splitProps } from "solid-js";

import { cn } from "@/lib/utils";

function CheckboxControl(props: CheckboxControlProps) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <CheckboxPrimitive.Control
      data-slot="checkbox-control"
      class={cn(
        "relative size-4 shrink-0 rounded border border-border bg-background shadow-xs",
        "overflow-hidden transition-colors",
        // default: near-black when checked
        "data-[state=checked]:border-foreground data-[state=checked]:bg-foreground",
        "data-[state=indeterminate]:border-foreground data-[state=indeterminate]:bg-foreground",
        // brand variant: indigo when checked
        "group-data-brand/checkbox:data-[state=checked]:border-brand group-data-brand/checkbox:data-[state=checked]:bg-brand",
        "group-data-brand/checkbox:data-[state=indeterminate]:border-brand group-data-brand/checkbox:data-[state=indeterminate]:bg-brand",
        // states
        "data-invalid:border-destructive",
        "data-focus-visible:ring-3 data-focus-visible:ring-ring/30",
        "group-data-brand/checkbox:data-focus-visible:ring-brand/30",
        local.class,
      )}
      {...rest}
    />
  );
}

function CheckboxIndicator(props: CheckboxIndicatorProps) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <CheckboxPrimitive.Indicator
      data-slot="checkbox-indicator"
      class={cn(
        "absolute inset-0 flex items-center justify-center text-background",
        "[&_svg]:size-3 [&_svg]:stroke-3",
        local.class,
      )}
      {...rest}
    />
  );
}

function CheckboxLabel(props: CheckboxLabelProps) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <CheckboxPrimitive.Label
      data-slot="checkbox-label"
      class={cn(
        "text-sm leading-none select-none",
        "data-disabled:cursor-not-allowed data-disabled:opacity-50",
        local.class,
      )}
      {...rest}
    />
  );
}

function CheckboxHiddenInput(props: CheckboxHiddenInputProps) {
  return <CheckboxPrimitive.HiddenInput data-slot="checkbox-input" {...props} />;
}

function CheckboxGroup(props: CheckboxGroupProps) {
  const [local, rest] = splitProps(props, ["class"]);
  return (
    <CheckboxPrimitive.Group
      data-slot="checkbox-group"
      class={cn("flex flex-col gap-2", local.class)}
      {...rest}
    />
  );
}

const CheckboxContext = CheckboxPrimitive.Context;

const checkboxRootClass = [
  "group/checkbox inline-flex w-fit items-center gap-2",
  "data-disabled:cursor-not-allowed data-disabled:opacity-50",
];

interface CheckboxRootProps extends ComponentProps<typeof CheckboxPrimitive.Root> {
  /** Fill with the brand colour when checked, in place of the text colour. */
  brand?: boolean;
}

/** Styled root with no parts — compose Control/Indicator/HiddenInput yourself. */
function CheckboxRoot(props: CheckboxRootProps) {
  const [local, rest] = splitProps(props, ["class", "brand"]);
  return (
    <CheckboxPrimitive.Root
      data-slot="checkbox"
      data-brand={local.brand ? "" : undefined}
      class={cn(checkboxRootClass, local.class)}
      {...rest}
    />
  );
}

interface CheckboxRootProviderProps extends ComponentProps<
  typeof CheckboxPrimitive.RootProvider
> {
  /** Fill with the brand colour when checked, in place of the text colour. */
  brand?: boolean;
}

/** Pair with `useCheckbox()` to drive the checkbox from outside. */
function CheckboxRootProvider(props: CheckboxRootProviderProps) {
  const [local, rest] = splitProps(props, ["class", "brand"]);
  return (
    <CheckboxPrimitive.RootProvider
      data-slot="checkbox"
      data-brand={local.brand ? "" : undefined}
      class={cn(checkboxRootClass, local.class)}
      {...rest}
    />
  );
}

/** The default box: check + indeterminate indicators and the hidden input. */
function CheckboxBox() {
  return (
    <>
      <CheckboxControl>
        <CheckboxIndicator>
          <CheckIcon />
        </CheckboxIndicator>
        <CheckboxIndicator indeterminate>
          <MinusIcon />
        </CheckboxIndicator>
      </CheckboxControl>
      <CheckboxHiddenInput />
    </>
  );
}

/** Assembled checkbox — children render after the box (typically a label). */
function Checkbox(props: CheckboxRootProps) {
  const [local, rest] = splitProps(props, ["children"]);
  return (
    <CheckboxRoot {...rest}>
      <CheckboxBox />
      {local.children}
    </CheckboxRoot>
  );
}

export {
  Checkbox,
  CheckboxRoot,
  CheckboxRootProvider,
  CheckboxBox,
  CheckboxControl,
  CheckboxIndicator,
  CheckboxHiddenInput,
  CheckboxLabel,
  CheckboxGroup,
  CheckboxContext,
};
export { useCheckbox, useCheckboxContext } from "@ark-ui/solid/checkbox";
export type { CheckboxCheckedState, CheckboxRootProps };
