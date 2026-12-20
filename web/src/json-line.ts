// A log line whose whole text is a JSON object or array, read for the tree.

/** One row of the tree, in the form that Ark UI's JSON tree draws. */
export interface JsonNode {
  /** Unique in the tree: the path to it, as JSON. */
  id: string;
  keyPath: string[];
  type: "object" | "array" | "string" | "number" | "boolean" | "null";
  value: unknown;
  children?: JsonNode[];
}

export interface JsonLine {
  value: unknown;
  /** The browser holds a number in it as a slightly different one. */
  roundsNumber: boolean;
  /** An object in it has the same key twice. Only the last one is kept. */
  repeatsKey: boolean;
  /** The browser puts keys that are whole numbers first, and that changes the order. */
  movesKey: boolean;
  /** It holds a -0, which the browser shows as 0. */
  dropsSign: boolean;
}

/** Reads a line's text, or gives undefined when it is not one JSON object or array. */
export function readJson(text: string): JsonLine | undefined {
  if (!/^\s*[[{]/.test(text)) return undefined;
  try {
    return { value: JSON.parse(text), ...whatParsingLoses(text) };
  } catch {
    return undefined;
  }
}

/** A string (with the colon after it when it is a key), a bracket or a number. */
const TOKENS = /"[^"\\]*(?:\\.[^"\\]*)*"(\s*:)?|[{}[\]]|-?\d[\d.eE+-]*/g;

/** Goes through text that is valid JSON and looks for what JSON.parse changes. */
function whatParsingLoses(text: string) {
  let roundsNumber = false;
  let repeatsKey = false;
  let movesKey = false;
  let dropsSign = false;
  // Every object or array that is open here: its keys so far, and the latest place
  // that one of them gets in the tree.
  const open: { keys: Set<string>; latest: number }[] = [];
  for (const [token, colon] of text.matchAll(TOKENS)) {
    if (token === "{" || token === "[") open.push({ keys: new Set(), latest: -1 });
    else if (token === "}" || token === "]") open.pop();
    else if (colon) {
      // "\u0061" and "a" are the same key.
      const key = JSON.parse(token.slice(0, -colon.length)) as string;
      const object = open.at(-1)!;
      if (object.keys.has(key)) repeatsKey = true;
      else {
        object.keys.add(key);
        const place = placeOf(key);
        if (place < object.latest) movesKey = true;
        object.latest = Math.max(object.latest, place);
      }
    } else if (!token.startsWith('"')) {
      const shown = String(Number(token));
      if (/^-0(?:\.0+)?(?:[eE]|$)/.test(token)) dropsSign = true;
      else if (shown !== token && plainNumber(shown) !== plainNumber(token)) {
        roundsNumber = true;
      }
    }
  }
  return { roundsNumber, repeatsKey, movesKey, dropsSign };
}

/**
 * Where JavaScript puts a key: whole numbers up to 2^32 - 2 come first, by their value,
 * and all other keys follow in the order of the text.
 */
function placeOf(key: string): number {
  const index = /^(?:0|[1-9]\d{0,9})$/.test(key) ? Number(key) : Infinity;
  return index < 2 ** 32 - 1 ? index : Infinity;
}

/** One way to write each number, so that 1.50, 15e-1 and 1.5 compare as equal. */
function plainNumber(text: string): string {
  const parts = /^(-?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/.exec(text);
  if (!parts) return text; // Infinity
  const [, sign, whole, fraction = "", exponent = "0"] = parts;
  const digits = (whole! + fraction).replace(/^0+/, "");
  const short = digits.replace(/0+$/, "");
  if (short === "") return "0";
  const power = Number(exponent) - fraction.length + digits.length - short.length;
  return `${sign}${short}e${power}`;
}

/** Longer arrays are split into branches of this many, so opening one stays quick. */
const GROUP = 100;

/**
 * The rows of the tree. Ark UI can make them itself, but it adds a "length" to every
 * array that the line does not have, and it stops at 20 levels.
 */
export function jsonNodes(value: unknown, keyPath: string[] = ["$"]): JsonNode {
  const id = JSON.stringify(keyPath);
  const child = (key: string | number, of: unknown) =>
    jsonNodes(of, [...keyPath, String(key)]);
  if (Array.isArray(value)) {
    let children = value.map((item, i) => child(i, item));
    if (children.length > GROUP) {
      const all = children;
      children = Array.from({ length: Math.ceil(all.length / GROUP) }, (_, i) => {
        const part = all.slice(i * GROUP, (i + 1) * GROUP);
        const name = `${i * GROUP}…${i * GROUP + part.length - 1}`;
        const path = [...keyPath, name];
        return {
          id: JSON.stringify(path),
          keyPath: path,
          type: "array",
          value: value.slice(i * GROUP, (i + 1) * GROUP),
          children: part,
        };
      });
    }
    return { id, keyPath, type: "array", value, children };
  }
  if (value !== null && typeof value === "object") {
    const children = Object.entries(value).map(([key, of]) => child(key, of));
    return { id, keyPath, type: "object", value, children };
  }
  // Ark UI redraws a text named "stack" as a stack trace, without its quotes and empty
  // lines. An invisible character in the name makes it a text like any other.
  if (typeof value === "string" && keyPath.at(-1) === "stack") {
    keyPath = [...keyPath.slice(0, -1), "stack\u200b"];
  }
  const type =
    value === null ? "null" : (typeof value as "string" | "number" | "boolean");
  return { id, keyPath, type, value };
}

/**
 * The ids of the branches that start open: those in the first `depth` levels. Of a long
 * array that is the first group only, because drawing every item can freeze the page.
 */
export function branchesTo(depth: number, node: JsonNode): string[] {
  if (depth === 0 || !node.children?.length) return [];
  if (Array.isArray(node.value) && node.value.length > GROUP) {
    return [node.id, node.children[0]!.id];
  }
  return [node.id, ...node.children.flatMap((child) => branchesTo(depth - 1, child))];
}
