# 0032. Stream new lines to the page over Server-Sent Events

- Status: accepted
- Date: 2026-12-20

## Context
The page shows stored lines, and a reload was the only way to see newer ones. Phase 6 wants a new line in every open tab within a second. Lines travel one way, from the hub to the browser. Storing must not wait for a browser: the hub confirms a line to its agent only once it is stored (ADR 0035), so a tab on a slow phone could otherwise hold up every container. A connection to a browser breaks often: a phone sleeps, a tunnel restarts, the hub is updated. What was stored meanwhile must show up afterwards, each line once. The hub may stand behind any proxy or tunnel (ADR 0037).

## Decision
`GET /api/live?container=…` answers with Server-Sent Events: a plain HTTP answer that does not end. The page reads it with `fetch` and puts the events together itself, in a few lines of code. There is no new dependency on either side.

- **Fan-out:** `internal/live` stands between receiving and storing. It passes each line to the store first. Only a line that was really added, not a repeat, is then handed to the tabs of its container, in the order of storing.
- **Slow tabs:** each tab has a queue of at most 5,000 lines or 8 MiB. Handing over a line only puts it in the queue. A tab whose queue is full is disconnected, and so is one that takes longer than 30 seconds for 64 KiB. A long line goes out in such pieces, so a slow browser that keeps reading gets all of it. It comes back by itself and asks for what it missed.
- **Positions:** every event says up to which position the tab now has everything: a random name for this run of the hub, and the number of the last stored line. A tab that comes back sends its position, and the hub reads the lines after it from the store. `/api/lines` gives a position too, read before the lines, so going live after loading the page misses nothing.
- **When that is not possible:** after a restart of the hub, or when a tab missed more than 5,000 lines of its container, or the hub has stored more than 50,000 lines of all containers since then, the hub says so and the page loads the newest lines again. The run's name is needed because SQLite may give the number of a deleted line to a new one after a restart. While the hub runs, the store never uses a number twice. The store's format does not change.
- **Login:** the stream is behind the same check as every route. Logging out, or logging in again in the same browser, ends it at once. A login that runs out ends it at the next sign of life.
- **Sign of life:** every 15 seconds, so that a proxy does not cut a quiet stream and the page notices a dead one: not one byte for 40 seconds. Any byte counts, not only a whole event, because one long line can take minutes on a slow connection. Headers ask proxies not to collect or compress the stream.
- **In the page:** following is off until asked for. A tab out of sight for a minute disconnects and catches up later, because a browser opens only about six connections to one site over plain HTTP.

## Alternatives considered
- **WebSocket:** also works, and carries messages both ways. But nothing needs to go back to the hub, Go's standard library has no WebSocket server, and the checks on who may connect would have to be written a second time.
- **Asking again every second:** the simplest, and no proxy can spoil it. But every open tab would query the store's one connection each second, also when nothing is new, and a line would take up to a second longer.
- **Having each tab read from the store instead of a queue:** no queue and no limit to choose. But then every line stored means one query per open tab, on the connection that storing needs.
- **The browser's built-in `EventSource`:** the page used it at first, and it needs no code to read events. But it tells of an event only once all of it has arrived. A 4 MB line at 50 kB/s then looks like a dead connection: the page gave up after 40 seconds, asked again and got the same line again, without end.
- **Splitting a long line into several events:** keeps `EventSource`. But the hub and the page would need rules for joining the parts and for a line that breaks off halfway, and a page loaded before the hub's update would not understand them.
- **The browser's own way to reconnect (`Last-Event-ID`):** less code. But `EventSource` does not say why it failed, so the page could not tell a lost hub from a login that ended, and it would have its own rhythm beside the banner's countdown.
- **A number for lines that survives restarts (`AUTOINCREMENT`):** tabs could catch up after a restart too. But it changes the store's format, and an older hub could then not open the file.

## Consequences
- Easier: the same cookie, the same checks and the same port as everything else, and `curl -N` shows a stream.
- Harder: every line must go through `live.Tail`. One that is written to the store directly reaches no tab until a reload.
- We live with: an open tab costs one connection and a little memory in the hub. After a restart of the hub the page starts from its newest lines and says so; the lines between are there under "Load older lines". Some proxies and tunnels may still hold a stream back or cut it. The page then says "Reconnecting" and keeps trying, but it is not live.

## Revisit when
- Something must travel from the page to the hub while it follows, such as a filter that changes.
- One view should follow several containers.
- A tunnel that someone uses holds the stream back. Then asking again every second or two is the way out.
