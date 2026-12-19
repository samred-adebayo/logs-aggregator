/**
 * JsonTreeView — parsed JSON as a tree whose objects and arrays open and close,
 * with keyboard navigation (Ark UI json-tree-view). Looks like TreeView.
 *
 * Usage (assembled):
 *   <JsonTreeView data={response} defaultExpandedDepth={1} aria-label="Response" />
 *
 *   // Draw some values yourself; return undefined to keep the default:
 *   <JsonTreeView
 *     data={response}
 *     renderValue={(node) => node.type === "text" && isUrl(node.value) ? <a … /> : undefined}
 *   />
 *
 * Or compose the parts, and drive them from outside with `useJsonTreeView()`:
 *   const tree = useJsonTreeView({ data: response });
 *   <JsonTreeViewRootProvider value={tree}>
 *     <JsonTreeViewTree />
 *   </JsonTreeViewRootProvider>
 *
 * Colors are CSS variables that fall back to theme tokens. Set any of them on
 * the tree or on an element around it:
 *   --json-tree-key, --json-tree-string, --json-tree-number,
 *   --json-tree-boolean, --json-tree-null, --json-tree-preview
 */
import {
  JsonTreeView as JsonTreeViewPrimitive,
  type JsonTreeViewRootProps,
  type JsonTreeViewRootProviderProps,
  type JsonTreeViewTreeProps,
} from "@ark-ui/solid/json-tree-view";
import { TreeView as TreeViewPrimitive } from "@ark-ui/solid/tree-view";
import ChevronRightIcon from "lucide-solid/icons/chevron-right";
import { type Accessor, createContext, type JSX, splitProps, useContext } from "solid-js";

import { cn } from "@/lib/utils";

type RenderValue = NonNullable<JsonTreeViewTreeProps["renderValue"]>;

const rootClass = "flex w-full min-w-0 flex-col gap-2 text-sm";

/**
 * `collapseStringsAfterLength`, handed from the root to the tree. Ark accepts
 * the option but always draws strings whole, so JsonTreeViewTree applies it.
 */
const StringLimitContext = createContext<Accessor<number | undefined>>(() => undefined);

/**
 * Closed branches are not drawn until first opened: a thousand objects freeze the
 * page otherwise. Pass `lazyMount={false}` to draw everything at once.
 */
function JsonTreeViewRoot(props: JsonTreeViewRootProps) {
  const [local, rest] = splitProps(props, ["class"]);
  const limit = () => props.collapseStringsAfterLength;
  return (
    <StringLimitContext.Provider value={limit}>
      <JsonTreeViewPrimitive.Root
        data-slot="json-tree-view"
        class={cn(rootClass, local.class)}
        lazyMount
        {...rest}
      />
    </StringLimitContext.Provider>
  );
}

/** Pair with `useJsonTreeView()` to drive it from outside. */
function JsonTreeViewRootProvider(props: JsonTreeViewRootProviderProps) {
  const [local, rest] = splitProps(props, ["class"]);
  const limit = () => props.value().options.collapseStringsAfterLength;
  return (
    <StringLimitContext.Provider value={limit}>
      <JsonTreeViewPrimitive.RootProvider
        data-slot="json-tree-view"
        class={cn(rootClass, local.class)}
        lazyMount
        {...rest}
      />
    </StringLimitContext.Provider>
  );
}

// Ark draws every row itself, so the rows are styled from the tree. `data-line`
// is on each row: a branch's control, or an item. Indents stop at half the
// width, which leaves deep rows room to wrap in a narrow container.
const treeClass = [
  "flex min-w-0 flex-col font-mono outline-none",
  // Rows
  "**:data-line:relative **:data-line:flex **:data-line:w-full **:data-line:cursor-pointer **:data-line:items-start **:data-line:gap-2",
  "**:data-line:rounded-md **:data-line:py-1.5 **:data-line:pr-2 **:data-line:select-none",
  "**:data-line:outline-none **:data-line:transition-colors",
  "**:data-line:hover:bg-muted **:data-line:data-selected:bg-muted **:data-line:data-selected:font-medium",
  "**:data-line:focus-visible:ring-2 **:data-line:focus-visible:ring-ring/40 **:data-line:focus-visible:ring-inset",
  "**:data-[part=branch-control]:pl-[min(calc((var(--depth)-1)*1rem+0.5rem),50%)]",
  // Leaves line up with branch text (past the chevron).
  "**:data-[part=item]:pl-[calc(min(calc((var(--depth)-1)*1rem+0.5rem),50%)+1.375rem)]",
  // Chevron, centered on the first line
  "**:data-[part=branch-indicator]:flex **:data-[part=branch-indicator]:h-[1lh] **:data-[part=branch-indicator]:shrink-0 **:data-[part=branch-indicator]:items-center",
  "**:data-[part=branch-indicator]:text-muted-foreground **:data-[part=branch-indicator]:transition-transform **:data-[part=branch-indicator]:duration-150",
  "**:data-[part=branch-indicator]:data-[state=open]:rotate-90",
  // Branches keep to one line. Leaves wrap, and their text can be copied.
  "**:data-[part=branch-text]:min-w-0 **:data-[part=branch-text]:flex-1 **:data-[part=branch-text]:truncate",
  "**:data-[part=item-text]:min-w-0 **:data-[part=item-text]:flex-1 **:data-[part=item-text]:wrap-anywhere **:data-[part=item-text]:whitespace-pre-wrap **:data-[part=item-text]:select-text",
  "**:data-[part=branch-content]:relative **:data-[part=branch-content]:overflow-hidden",
  "**:data-[part=branch-indent-guide]:absolute **:data-[part=branch-indent-guide]:inset-y-0 **:data-[part=branch-indent-guide]:z-10 **:data-[part=branch-indent-guide]:w-px **:data-[part=branch-indent-guide]:bg-border",
  "**:data-[part=branch-indent-guide]:left-[calc(min(calc((var(--depth)-1)*1rem+0.5rem),50%)+0.5rem)]",
  // Colors. Whatever has no color of its own here shows as a preview.
  "**:data-[part=branch-text]:text-[color:var(--json-tree-preview,var(--muted-foreground))]",
  "**:data-[part=item-text]:text-[color:var(--json-tree-preview,var(--muted-foreground))]",
  "**:data-[kind=key]:text-[color:var(--json-tree-key,var(--foreground))]",
  "**:data-[type=string]:text-[color:var(--json-tree-string,var(--success))]",
  "**:data-[type=number]:text-[color:var(--json-tree-number,var(--brand))]",
  "**:data-[type=bigint]:text-[color:var(--json-tree-number,var(--brand))]",
  "**:data-[type=boolean]:text-[color:var(--json-tree-boolean,var(--warning))]",
  "**:data-[type=null]:text-[color:var(--json-tree-null,var(--muted-foreground))] **:data-[type=null]:italic",
  "**:data-[type=undefined]:text-[color:var(--json-tree-null,var(--muted-foreground))] **:data-[type=undefined]:italic",
];

/** The first `limit` characters of a string value, or undefined if it fits. */
function shorten(value: unknown, limit: number | undefined): string | undefined {
  // Ark gives a string value as text in double quotes, and nothing else that way.
  if (limit === undefined || typeof value !== "string" || !/^".*"$/s.test(value)) return;
  const text = value.slice(1, -1);
  if (text.length <= limit) return;
  // Don't cut an emoji in half.
  return `"${text.slice(0, limit).replace(/[\uD800-\uDBFF]$/, "")}…"`;
}

/** Every row of the tree, drawn from the root's data. */
function JsonTreeViewTree(props: JsonTreeViewTreeProps) {
  const [local, rest] = splitProps(props, [
    "class",
    "arrow",
    "indentGuide",
    "renderValue",
  ]);
  const limit = useContext(StringLimitContext);

  const renderValue: RenderValue = (node) => {
    const custom = local.renderValue?.(node);
    if (custom !== undefined && custom !== null) return custom;
    const short = node.type === "text" ? shorten(node.value, limit()) : undefined;
    return short === undefined ? undefined : (
      <span title={String((node as { value: unknown }).value)}>{short}</span>
    );
  };

  // Ark reads these more than once per branch, to test them and then to draw
  // them. Functions build one element per branch, where a plain element would be
  // built on each read and break hydration.
  const arrow = () => local.arrow ?? <ChevronRightIcon class="size-3.5" />;
  const indentGuide = () => {
    const guide = local.indentGuide ?? true;
    return guide === true ? <TreeViewPrimitive.BranchIndentGuide /> : guide;
  };

  return (
    <JsonTreeViewPrimitive.Tree
      data-slot="json-tree-view-tree"
      class={cn(treeClass, local.class)}
      arrow={arrow as unknown as JSX.Element}
      indentGuide={indentGuide as unknown as JSX.Element}
      renderValue={renderValue}
      {...rest}
    />
  );
}

// ─── Assembled ────────────────────────────────────────────────────────────────

interface JsonTreeViewProps extends Omit<JsonTreeViewRootProps, "children"> {
  /** Icon that opens a branch. A chevron unless set. */
  arrow?: JSX.Element;
  /** Vertical line marking a branch's children. Default true. */
  indentGuide?: JSX.Element;
  /** Draws a piece of a value. Return undefined to keep the default. */
  renderValue?: RenderValue;
}

/** The whole tree from `data`, which is JSON that is already parsed. */
function JsonTreeView(props: JsonTreeViewProps) {
  const [tree, root] = splitProps(props, [
    "arrow",
    "indentGuide",
    "renderValue",
    "aria-label",
  ]);
  return (
    <JsonTreeViewRoot {...root}>
      <JsonTreeViewTree {...tree} />
    </JsonTreeViewRoot>
  );
}

export { JsonTreeView, JsonTreeViewRoot, JsonTreeViewRootProvider, JsonTreeViewTree };
export type {
  JsonTreeViewProps,
  JsonTreeViewRootProps,
  JsonTreeViewRootProviderProps,
  JsonTreeViewTreeProps,
};
export { useJsonTreeView } from "@ark-ui/solid/json-tree-view";
