# 0083. Remember in the browser which errors were seen, and add up the hub's counts

- Status: accepted
- Date: 2026-12-25

## Context
The page marks each container that logged error lines since the reader last opened it. Each container was opened at another time, but `GET /api/containers?errors_since=<time>` (ADR 0082) counts since one time for all of them. One request per container would multiply the reads on the store's one connection. The hub's counts are cheap for the last day only: an older time is read from the store at each request, and may stay `null`, which means "not known yet". Counts are also `null` for a while after a start of a busy hub. The hub knows one user and keeps nothing about what they have read.

## Decision
Each browser keeps the marks itself, in `localStorage`, and asks for all containers with one request.

- **Adding up:** the browser keeps one start time for all containers, and for each container the last count and its mark. When a count has grown, the mark grows by as much. When it fell, because lines were deleted, the mark stays.
- **Clearing:** opening a container sets its mark to 0 and notes that it was seen. So do choosing a range for it and following it live. The first number that the hub gives to a request sent after that is where counting starts again. The note is kept in `localStorage` until then.
- **Not known yet:** a `null` changes neither the count nor the mark. A container that never had a number shows "?" instead of a mark.
- **Asking:** every 30 seconds while the tab is visible, when it becomes visible, and when a container is opened or left. A request that fails is dropped without a banner, and the next one makes up for it.
- **Moving the start:** when it is more than 12 hours before the current hour, it moves to 6 hours before it. The page asks for the counts since the new and the old start, and carries the marks over. That is two requests, or three after a long absence, however many containers there are.
- **First visit:** the marks count the last 24 hours.

## Alternatives considered
- **One request per container, each with its own time:** exact and simple, but 30 containers would mean 30 requests every 30 seconds, for every open page.
- **Let the hub take a time per container:** one exact request, but it changes the hub's API, and times older than a day would still be read from the store at each request.
- **Keep what was read in the hub:** the same marks on the phone and the laptop, but it needs a place in the store, a way to write from a page that only reads today, and an answer to who the reader is without a login.
- **Count the last 24 hours only, and forget the rest:** no start to move, but errors from Friday evening would be gone on Monday.
- **For a container opened while its count is `null`, ask again since the time it was opened:** it would also mark the errors between the opening and the first number. But each such container needs a request of its own, and the time would come from the browser's clock while the lines carry their server's.

## Consequences
- Easier: no change to the hub or its store, and one small request per check.
- Harder: the page has to move the start with care, and two tabs share one entry.
- We live with: each browser has marks of its own, and clearing its site data starts them again. The names of the containers stay in the browser after logging out. A mark can be one too high when an error arrives just while the start moves. After a long absence on a busy hub, a mark may cover only the last 24 hours. An error that arrives after a container was opened, but before the hub's next number for it, counts as seen: usually a moment, but longer while the count is `null`.

## Revisit when
- The owner clears the same marks on two devices often enough to complain.
- A second person uses the hub.
- Marks are seen to be wrong by more than one or two.
- "?" stays for more than a few minutes after a normal start of the hub.
