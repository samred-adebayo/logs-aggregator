import { fireEvent, screen } from "@solidjs/testing-library";
import { beforeEach, describe, expect, test, vi } from "vite-plus/test";

import { hub, line, older, open, setWidth, texts } from "./test-page";

const SHOP = "/?host=vps-1&container=shop-api";
const banner = () => document.querySelector("[data-slot=connection-banner]");
const bannerText = () => banner()?.querySelector("span")?.textContent;
const seconds = (n: number) => vi.advanceTimersByTimeAsync(n * 1000);
const tries = () => hub.refused.length;

beforeEach(() => {
  vi.useFakeTimers({
    now: Date.parse("2026-12-18T13:02:40.500Z"),
    toFake: ["Date", "setInterval", "clearInterval", "setTimeout", "clearTimeout"],
  });
});

/** Opens a container with one line, and with older ones that can be asked for. */
async function withLines() {
  open(SHOP);
  await hub.containers(["vps-1", "shop-api"], ["vps-1", "redis"]);
  await hub.lines(0, [line("loaded")], "1.1");
  await screen.findByText("loaded");
}
const lose = async () => {
  hub.up = false;
  fireEvent.click(older()!);
  await vi.waitFor(() => expect(banner()).toBeTruthy());
};

describe("no answer from the hub", () => {
  test("is asked again after 2, 4, 8 and 16 seconds, and then every 30", async () => {
    await withLines();
    await lose();
    expect(bannerText()).toBe("Can't reach the hub. Trying again in 2 seconds.");
    let asked = tries();
    for (const wait of [2, 4, 8, 16, 30, 30]) {
      expect(bannerText()).toContain(`in ${wait} seconds`);
      await seconds(wait - 1);
      expect(bannerText()).toContain("in 1 second.");
      expect(tries()).toBe(asked);
      await seconds(1);
      expect(tries()).toBe(++asked);
    }
  });

  test("keeps the lines, and finishes the request when the hub is back", async () => {
    await withLines();
    await lose();
    expect(texts()).toEqual(["loaded"]);
    expect(screen.getByText("1 line, loaded before the connection dropped")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    hub.up = true;
    await seconds(2);
    const { url } = await hub.lines(1, [line("older")]);
    expect(url.searchParams.get("cursor")).toBe("1.1");
    await screen.findByText("older");
    expect(texts()).toEqual(["older", "loaded"]);
    expect(banner()).toBeNull();
    expect(screen.getByText("2 lines, oldest first")).toBeTruthy();
  });

  test("starts at 2 seconds again after the hub was back", async () => {
    await withLines();
    await lose();
    await seconds(2 + 4);
    expect(bannerText()).toContain("in 8 seconds.");
    hub.up = true;
    await seconds(8);
    await hub.lines(1, [line("older")], "1.0");
    await screen.findByText("older");
    expect(banner()).toBeNull();
    await lose();
    expect(bannerText()).toContain("in 2 seconds.");
  });

  test("“Try now” again and again does not make the next wait longer", async () => {
    await withLines();
    await lose();
    await seconds(2);
    expect(bannerText()).toContain("in 4 seconds.");
    for (let i = 0; i < 5; i++) {
      const before = tries();
      fireEvent.click(screen.getByRole("button", { name: "Try now" }));
      await vi.waitFor(() => expect(tries()).toBe(before + 1));
      await vi.waitFor(() => expect(bannerText()).toContain("in 4 seconds."));
    }
  });

  test("“Try now” asks at once", async () => {
    await withLines();
    await lose();
    await seconds(2);
    hub.up = true;
    fireEvent.click(screen.getByRole("button", { name: "Try now" }));
    expect(bannerText()).toContain("Trying again now.");
    await hub.lines(1, [line("older")]);
    await screen.findByText("older");
    expect(banner()).toBeNull();
    await seconds(60);
    expect(hub.count("/api/lines")).toBe(2);
  });

  test("keeps the lines of the range before, and then shows the new ones", async () => {
    await withLines();
    hub.up = false;
    fireEvent.click(screen.getByRole("radio", { name: "1 hour" }));
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    expect(screen.getByRole("region", { name: "Lines" })).toBeTruthy();
    expect(texts()).toEqual(["loaded"]);
    expect(older()).toBeNull();
    hub.up = true;
    await seconds(2);
    await hub.lines(1, [line("from the hour")]);
    await screen.findByText("from the hour");
    expect(texts()).toEqual(["from the hour"]);
    expect(banner()).toBeNull();
  });

  test("a hub that accepts requests and never answers is treated the same", async () => {
    await withLines();
    hub.silent = true;
    fireEvent.click(older()!);
    await seconds(14);
    expect(banner()).toBeNull();
    await seconds(1);
    expect(bannerText()).toBe("Can't reach the hub. Trying again in 2 seconds.");
    fireEvent.click(screen.getByRole("button", { name: "Try now" }));
    expect(bannerText()).toContain("Trying again now.");
    await vi.waitFor(() => expect(tries()).toBe(2));
    // The new try gets no answer either, so "Try now" works again. It was the reader's
    // own, so the next wait is no longer than it was.
    await seconds(15);
    expect(bannerText()).toContain("in 2 seconds.");
    hub.silent = false;
    fireEvent.click(screen.getByRole("button", { name: "Try now" }));
    await hub.lines(1, [line("older")]);
    await screen.findByText("older");
    expect(banner()).toBeNull();
  });

  test("a proxy that says the hub is down is treated the same", async () => {
    await withLines();
    hub.proxy = 502;
    await lose();
    expect(bannerText()).toBe("Can't reach the hub. Trying again in 2 seconds.");
    expect(texts()).toEqual(["loaded"]);
    expect(screen.queryByRole("alert")).toBeNull();
    await seconds(2);
    expect(tries()).toBe(2);
    expect(bannerText()).toContain("in 4 seconds.");
    hub.up = true;
    await seconds(4);
    await hub.lines(1, [line("older")]);
    await screen.findByText("older");
    expect(texts()).toEqual(["older", "loaded"]);
    expect(banner()).toBeNull();
  });

  test("an error from the hub is an error, not a lost connection", async () => {
    await withLines();
    await lose();
    hub.up = true;
    await seconds(2);
    const answer = { status: 500, body: { error: "internal error" } };
    (await hub.request("/api/lines", 1)).reply(answer);
    expect((await screen.findByRole("alert")).textContent).toContain("internal error");
    expect(banner()).toBeNull();
    await seconds(60);
    expect(hub.count("/api/lines")).toBe(2);
  });

  test("leaves nothing running after another container is chosen", async () => {
    await withLines();
    await lose();
    const asked = tries();
    hub.up = true;
    fireEvent.click(screen.getByRole("link", { name: "redis" }));
    await hub.lines(1, [line("from redis")]);
    await screen.findByText("from redis");
    expect(banner()).toBeNull();
    await seconds(120);
    expect([tries(), hub.count("/api/lines")]).toEqual([asked, 2]);
  });

  test("covers every request of a new page with one banner", async () => {
    hub.up = false;
    open(SHOP);
    // Is a login needed, the containers, and the lines.
    await vi.waitFor(() => expect(tries()).toBe(3));
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    expect(document.querySelectorAll("[data-slot=connection-banner]")).toHaveLength(1);
    hub.up = true;
    await seconds(2);
    await hub.containers(["vps-1", "shop-api"]);
    await hub.lines(0, [line("here")]);
    expect(await screen.findByText("here")).toBeTruthy();
    expect(await screen.findByRole("link", { name: "shop-api" })).toBeTruthy();
  });

  test("shows on the phone's container list", async () => {
    setWidth(390);
    hub.up = false;
    open("/");
    await vi.waitFor(() => expect(banner()).toBeTruthy());
    expect(banner()!.closest("[hidden]")).toBeNull();
  });

  test("is said once to a screen reader, not every second", async () => {
    await withLines();
    const status = screen.getAllByRole("status").find((s) => s.className === "sr-only")!;
    expect(status.textContent).toBe("");
    const said = vi.fn<() => void>();
    const watch = new MutationObserver(said);
    watch.observe(status, { childList: true, characterData: true, subtree: true });
    await lose();
    await seconds(20);
    expect(status.textContent).toContain("Can't reach the hub.");
    expect(said).toHaveBeenCalledTimes(1);
    expect(banner()!.closest("[role=status], [role=alert], [aria-live]")).toBeNull();
    watch.disconnect();
  });
});

describe("no logs yet", () => {
  let hidden = false;
  beforeEach(() => {
    hidden = false;
    vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  });
  const setHidden = (to: boolean) => {
    hidden = to;
    document.dispatchEvent(new Event("visibilitychange"));
  };
  const asked = () => hub.count("/api/containers");

  test("shows the commands and asks every 5 seconds until a container appears", async () => {
    open("/");
    await hub.containers();
    await screen.findByText("No logs yet");
    expect([...document.querySelectorAll("pre")].map((p) => p.textContent)).toEqual([
      "hub token -tls-file hub.pem > token",
      "agent -hub [HUB ADDRESS]:7070 -key-file agent.key -token-file token",
    ]);
    await seconds(4);
    expect(asked()).toBe(1);
    await seconds(1);
    expect(asked()).toBe(2);
    // One that is not answered yet is not asked again.
    await seconds(5);
    expect(asked()).toBe(2);
    (await hub.request("/api/containers", 1)).reply({
      body: { containers: [{ host: "vps-1", container: "web" }] },
    });
    expect(await screen.findByRole("link", { name: "web" })).toBeTruthy();
    expect(screen.queryByText("No logs yet")).toBeNull();
    await seconds(30);
    expect(asked()).toBe(2);
  });

  test("does not ask while the tab is hidden, and asks when it is back", async () => {
    open("/");
    await hub.containers();
    await screen.findByText("No logs yet");
    setHidden(true);
    await seconds(30);
    expect(asked()).toBe(1);
    setHidden(false);
    expect(asked()).toBe(2);
  });
});

describe("no lines", () => {
  test("in a range: why, and a button to the latest lines", async () => {
    open(`${SHOP}&range=15m`);
    await hub.lines(0, []);
    expect(await screen.findByText("No lines in this range")).toBeTruthy();
    expect(screen.getByText(/^Either shop-api logged nothing/)).toBeTruthy();
    expect(screen.getByText("0 lines")).toBeTruthy();
    expect(screen.getByText("Times are local (UTC+5:30)")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Show the latest lines" }));
    const { url } = await hub.lines(1, [line("latest")]);
    expect(url.searchParams.has("start")).toBe(false);
    expect(await screen.findByText("latest")).toBeTruthy();
  });

  test("at all: no button, because there is nothing later", async () => {
    open(SHOP);
    await hub.lines(0, []);
    expect(await screen.findByText(/has no lines from this container/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Show the latest lines" })).toBeNull();
  });
});
