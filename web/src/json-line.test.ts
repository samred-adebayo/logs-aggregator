import { describe, expect, test } from "vite-plus/test";

import { branchesTo, type JsonNode, jsonNodes, readJson } from "./json-line";

describe("readJson", () => {
  test.each(['{"a":1}', " [1, 2] ", "{}", '{"a":[{"b":null}]}'])("reads %s", (text) => {
    expect(readJson(text)).toEqual({
      value: JSON.parse(text),
      roundsNumber: false,
      repeatsKey: false,
      movesKey: false,
      dropsSign: false,
    });
  });

  test.each(['INFO {"order":1}', '{"a":1} done', "{broken", "12", '"text"', "null", ""])(
    "leaves %j as text",
    (text) => expect(readJson(text)).toBeUndefined(),
  );

  test.each([
    ['{"n":12345678901234567890}', true],
    ["[9007199254740993]", true],
    ["[0.1234567890123456789]", true],
    ["[1e400]", true],
    ["[1e-400]", true],
    ["[9007199254740991, 0.1, -2.50, 1E3, 100e-2, 0.0, -0, 1e21, 1.5e-9]", false],
    ['{"12345678901234567890":"12345678901234567890"}', false],
  ])("%s rounds a number: %s", (text, rounds) => {
    expect(readJson(text)!.roundsNumber).toBe(rounds);
  });

  test.each([
    ['{"a":1,"a":2}', true],
    ['{"a":1,"\\u0061":2}', true],
    ['{"x":{"a":1, "a" : 2}}', true],
    ['{"a":1,"b":{"a":1},"c":[{"a":1},{"a":1}]}', false],
    ['{"a":"a\\":","b":"a"}', false],
    ['["a","a"]', false],
  ])("%s repeats a key: %s", (text, repeats) => {
    expect(readJson(text)!.repeatsKey).toBe(repeats);
  });
});

describe("what else a tree changes", () => {
  test.each([
    ['{"b":1,"2":2}', true],
    ['{"2":1,"1":2}', true],
    ['{"a":{"x":1,"0":2}}', true],
    ['[{"x":1},{"0":2}]', false],
    ['{"1":1,"2":2,"b":3}', false],
    // Not the way JavaScript writes a whole number, or too large: a key like any other.
    ['{"b":1,"01":2,"1.5":3,"-1":4,"4294967295":5}', false],
    ['{"b":1,"4294967294":2}', true],
    // A repeated key stays where it came first.
    ['{"1":1,"b":2,"1":3}', false],
  ])("%s moves a key: %s", (text, moves) => {
    expect(readJson(text)!.movesKey).toBe(moves);
    // That is what this browser does too.
    const keys = [...text.matchAll(/"([^"]*)":/g)].map((m) => m[1]!);
    const objects = JSON.stringify(JSON.parse(text));
    const now = [...objects.matchAll(/"([^"]*)":/g)].map((m) => m[1]!);
    expect(now.join() !== [...new Set(keys)].join()).toBe(moves);
  });

  test.each([
    ["[-0]", true],
    ["[-0.0]", true],
    ["[-0e5]", true],
    ["[0, -0.5, -10]", false],
    ['["-0"]', false],
  ])("%s drops a sign: %s", (text, drops) => {
    expect(readJson(text)!.dropsSign).toBe(drops);
  });
});

describe("jsonNodes", () => {
  const ids = (node: JsonNode): string[] => [
    node.id,
    ...(node.children ?? []).flatMap(ids),
  ];

  test("has a row for everything in the line and nothing else", () => {
    const root = jsonNodes(JSON.parse('{"a.b":[true],"a":{"b":[false]}}'));
    expect(ids(root)).toEqual([
      '["$"]',
      '["$","a.b"]',
      '["$","a.b","0"]',
      '["$","a"]',
      '["$","a","b"]',
      '["$","a","b","0"]',
    ]);
  });

  test("goes as deep as the line does", () => {
    let node: JsonNode | undefined = jsonNodes(
      JSON.parse("[".repeat(50) + "]".repeat(50)),
    );
    let depth = 0;
    while (node) [node, depth] = [node.children?.[0], depth + 1];
    expect(depth).toBe(50);
  });

  test("splits a long array into branches", () => {
    const { children } = jsonNodes(Array.from({ length: 250 }, (_, i) => i));
    expect(children!.map((c) => c.keyPath.at(-1))).toEqual([
      "0…99",
      "100…199",
      "200…249",
    ]);
    expect(children![2]!.children!.map((c) => c.value)).toEqual(
      Array.from({ length: 50 }, (_, i) => 200 + i),
    );
  });

  test("opens the first two levels", () => {
    const root = jsonNodes({ a: { b: { c: 1 } }, d: 1, e: [] });
    expect(branchesTo(2, root)).toEqual(['["$"]', '["$","a"]']);
  });

  test("opens only the first group of a long array", () => {
    const long = Array.from({ length: 250 }, (_, i) => ({ i }));
    expect(branchesTo(2, jsonNodes(long))).toEqual(['["$"]', '["$","0…99"]']);
    expect(branchesTo(2, jsonNodes({ items: long, a: { b: 1 } }))).toEqual([
      '["$"]',
      '["$","items"]',
      '["$","items","0…99"]',
      '["$","a"]',
    ]);
    // One of 100 is not split, and opens as any short one does.
    expect(branchesTo(2, jsonNodes(long.slice(0, 100)))).toHaveLength(101);
  });
});
