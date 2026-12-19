import LoaderCircleIcon from "lucide-solid/icons/loader-circle";
import { type ComponentProps, splitProps } from "solid-js";

import { cn } from "@/lib/utils";

export function Spinner(props: ComponentProps<"svg">) {
  const [local, others] = splitProps(props, ["class"]);
  return (
    <LoaderCircleIcon
      data-slot="spinner"
      role="status"
      aria-label="Loading"
      class={cn("size-4 animate-spin", local.class)}
      {...others}
    />
  );
}
