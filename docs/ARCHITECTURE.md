# Architecture: what is built today

This file describes what is on `main` today: the agent, the hub and its web page, and how one log line gets from an app to the hub's store and the browser. The design for v1 is in the [README](../README.md) and [docs/PLAN.md](PLAN.md); parts that are not built are marked here as such.

## The path of a log line

Everything in it is built.

```mermaid
flowchart LR
  subgraph VPS["VPS"]
    apps["App containers"]
    engine["Docker Engine (socket, Engine API)"]
    subgraph agent["Agent"]
      cmdagent["cmd/agent"]
      dockerlogs["internal/dockerlogs"]
      watch["internal/watch"]
      follow["internal/follow"]
      logstream["internal/logstream"]
      loglineA["internal/logline: Line, Printer"]
      hubclient["internal/hub: Client"]
    end
    agentout["Agent's own stdout (no -hub)"]
  end
  subgraph Hub["Hub"]
    cmdhub["cmd/hub"]
    hubserver["internal/hub: Server"]
    storage["internal/store: SQLite file"]
    hubquery["hub query"]
    webapi["internal/webapi: page files, JSON API"]
    webui["web: compiled page (web/dist)"]
    livetail["internal/live: Tail"]
  end
  browser["Browser: runs the page"]
  enrollpkg["internal/enroll: join token, agent key, hub certificate"]
  webauth["internal/webauth: password file, sessions"]

  apps --> engine
  engine --> dockerlogs
  cmdagent --> watch
  watch --> follow
  follow --> dockerlogs
  follow --> logstream
  follow --> loglineA
  loglineA -->|"with -hub"| hubclient
  loglineA -->|"without -hub"| agentout
  hubclient -->|"gRPC Hub.Deliver stream with acknowledgements (proto/logsv1; Hub.Push stays for older agents): TLS with -tls-file and -key-file, otherwise plaintext and loopback only"| hubserver
  cmdhub --> hubserver
  hubserver -->|"each line"| livetail
  livetail -->|"first"| storage
  hubquery --> storage
  storage --> webapi
  cmdhub --> webapi
  webapi -->|"may this browser read?"| webauth
  webui -->|"embedded in the binary"| webapi
  webapi -->|"HTTP, on loopback unless there is a password: page files, then JSON"| browser
  livetail -->|"then, if it was new"| webapi
  webapi -->|"new lines: GET /api/live, Server-Sent Events"| browser
  hubclient --> enrollpkg
  hubserver --> enrollpkg
```

### One line, hop by hop

1. An app prints a line, for example with `fmt.Println`. Docker keeps it as stdout or stderr output of that container.
2. `dockerlogs.Source.Logs` asks the Docker Engine API for that container's logs, with timestamps, following, from a given time. Docker answers with a framed stream: an 8-byte header (which stream, how long) and then the bytes.
3. `logstream.Split` reads the frames and emits each complete line, without its newline, with its stream (stdout or stderr).
4. `logstream.CutTimestamp` cuts Docker's timestamp off the front of the line.
5. `follow.Stream` skips lines it already sent (see `Position` below), then calls `sink.Send` once with a `logline.Line` (its time, stream and text, and the container's name, ID, image and Compose project and service; the agent's sink wrapper adds the host, and on the TLS link the hub overwrites it with the host the agent enrolled as).
6. The sink is either the local `logline.Printer` (no `-hub`: the line is printed on the agent's stdout and the path ends here) or the `hub.Client`.
7. `hub.Client.Send` calls `hub.ToProto` and keeps the line in memory until the hub confirms it. One goroutine of the client sends the kept lines, oldest first, on the open `Deliver` stream (`stream.Send`). Text travels as bytes, because it may not be valid UTF-8.
8. On the hub, `Server.Deliver` (on the TLS link, after checking the agent's key) receives it, converts it back with `hub.FromProto`, and hands it to its sink. Once the sink has returned, the hub acknowledges the line, and the client forgets it. Agents that predate acknowledgements use `Server.Push`, which acknowledges nothing.
9. The hub's sink is `live.Tail`. It first passes the line to `store.Store`, which inserts the line into the SQLite file at `-db`, unless the store already holds that many identical lines (a repeat, ADR 0035). `hub query` reads it back later and prints it with `logline.Format`.
10. In the browser, the page asks `GET /api/lines` for the chosen container. `internal/webapi` reads the lines from the store and answers with JSON, and the page shows each one as text, in local time.
11. In a tab that follows the container, the line comes by itself. When the store says that the line was really added, `live.Tail` puts it in the queue of each such tab and returns, so the agent's confirmation waits for no browser. For each tab, one goroutine in `internal/webapi` takes lines from its queue and writes them to the open `GET /api/live` answer. The page collects them for 150 ms, puts each in its place by time, and draws them together.

### When a tab misses lines

Every event of a live stream, and every answer of `/api/lines`, carries a **position**: `<run>.<id>`, which means "you now have every line stored up to this one". `run` is a random name that the hub gives itself at each start, and `id` is the line's number in the store. The page keeps the last one it heard. When its connection breaks, it opens a new stream with `after=<position>`:

1. `internal/webapi` first joins the tab to `live.Tail`. In the same step it learns the number of the last stored line, the boundary. Later lines go into the tab's queue from then on.
2. It reads the lines between the tab's position and the boundary from the store, at most 500 at a time and fewer when they are long: a read ends with the line that brings its text to 1 MiB. So a tab that catches up holds little memory, and storing waits only briefly. It sends them in batches. No result of the store stays open while it writes to the browser.
3. It goes on with the queue. Every line is on one side of the boundary, so none is missed and none comes twice.

If `run` is another one, the hub was restarted, and the number may since belong to another line. The hub then sends `reset`, and the page loads the newest lines again and says so. The same happens when a tab missed more than 5,000 lines of its container, or the store holds more than 50,000 lines of all containers since then.

**A slow tab** never slows down anything else. Its queue holds at most 5,000 lines or 8 MiB of text. When that is full, the tab is dropped: its stream ends, and the page comes back for what it missed as above. A browser that stops reading fills its connection first; each 64 KiB may take 30 seconds, and then the hub closes it. A slow browser that keeps reading gets a long line whole, however long that takes.

### When a container restarts

In watch mode (`agent` with no container argument), `internal/watch` remembers, for each container, a `follow.Position`: the time of the latest line sent, and how many sent lines carried exactly that time. When a container stops and starts again, `watch` follows it again from that saved position. Docker may resend lines stamped exactly at the `since` time, so `Position.Seen` is how many of those to skip. This holds whether the restart overlaps the old follower or the container was not followed for a while. Single-container mode (`agent <name>`), with a hub, asks it once where to resume, as watch mode does the first time it opens a container (ADR 0053); without a hub it starts from nothing. It ends when that container stops and does not reopen a restarted container.

### When the hub goes away

The agent keeps going when the hub goes away (ADR 0035). `Client` keeps every line in memory until the hub has confirmed it, up to 16 MiB for all containers together; past that `Send` blocks, the followers stop reading, and later lines wait in Docker's own log files. One goroutine owns the link: after a failure it reconnects with a fresh connection, waiting 250 ms, then twice as long each time up to 15 s, and sends the unconfirmed lines again, oldest first. The agent writes one `lost connection to hub at <addr>` message at the first failure and one `connection to hub at <addr> is back` message when the hub confirms a line, however many tries and lines come between. The hub stores a resent line once: a line carries its occurrence (the count of identical lines of its stream, counted by `follow.Stream`), and the store inserts it only if it holds fewer identical lines. The agent exits with 1 only when trying again cannot help: the hub does not accept its key (unknown or revoked), or the certificate is not the pinned one, at the start or after any reconnect. A line over 4 MiB, or one the hub refuses for an invalid time or stream, is dropped with one message that names its container but not its text. Lines kept in memory are lost if the agent stops before the hub confirms them; Docker still has them. After a restart, in watch mode and in single-container mode with a hub, the agent asks the hub for each container's newest stored time (`Client.Resume`, ADR 0053), waiting while the hub is away, and reads from one second before it; the hub skips the repeats. A hub that cannot answer, or a container with no stored lines of that ID, means a read from the start, with one message per agent run.

### Which lines count as errors

`logline.IsError` says from a line's text alone whether it reports an error. It does not see the stream: a line on stderr is no more an error than one on stdout. The hub uses it to mark every line it sends the page, to give only the error lines when asked, and to count them (below). The page marks those lines in red, can show them alone and marks containers with new ones (see [`web`](#web-the-page)). The hub sends no message.

**A JSON line** starts with `{`, then a `"` or `}` (spaces may come before and between). Only a level field of the outermost object counts, never one nested deeper, and never the message.

- Field names, in any case: `level`, `lvl`, `severity`, `loglevel`, `levelname`, `log.level`.
- Error values, in any case: `error`, `err`, `fatal`, `critical`, `crit`, `panic`, `alert`, `emergency`, `emerg`. In `level`, the numbers `50` and `60` count too, which is how pino and bunyan write error and fatal.
- Keys and values are compared as written: escapes are not decoded.

So `{"level":"error","msg":"x"}` and `{"severity":"CRITICAL"}` are errors, and `{"level":"info","msg":"error page shown"}` and `{"data":{"level":"error"}}` are not.

**Any other line:** only its first 200 bytes count (a level that starts within them counts). Text in double quotes and colour codes are ignored. A level is one of:

- a field such as `level=error` or `level="error"`, with the names and words above;
- a level word in capitals standing alone, such as `ERROR payment failed` or `npm ERR! x`;
- a level word in any case in square brackets, such as `[error]`;
- a level word in any case with a colon, such as `panic: x` or `Error: x`, as the first word after any timestamp.

A word stands alone when it has the line's start, a space, a tab, `[`, `(`, `<`, `|` or a colour code before it, and the line's end, a space, a tab, a carriage return, `]`, `)`, `>`, `|`, `:`, `,`, `!` or a colour code after it. Words that start with a digit, or with `[` and a digit, count as the timestamp.

**The first level found decides.** The levels that are not errors are `trace`, `trc`, `debug`, `dbg`, `info`, `inf`, `information`, `notice`, `warn`, `wrn` and `warning`, so `INFO retry after ERROR` is not an error, and neither is `level=info msg="ERROR page"`. A level field with any other value is skipped, and the search goes on.

**Crashes** count too, at the start of the line after any timestamp: `Traceback (most recent call last):`, `fatal error:`, `Exception in thread `, and a first word that ends in `Error:` or `Exception:`, such as `TypeError:`. A level at that place decides first: `ERROR:root:x` is an error, and `WARNING:root:ValueError: x`, `INFO:shop:TypeError: x` and `[INFO]TypeError: x` are not.

**What it gets wrong:**

- Missed: `Error connecting to db` (no colon, no capitals), Kubernetes-style `E0102 …`, .NET's `fail:`, Apache's `[core:error]`, and JSON after a prefix.
- Counted wrongly: `0 ERROR lines found`, and `{"sensor":"tank","level":50}`.
- One crash can give several error lines, such as `Traceback` and later `ValueError:`.

### How errors are counted

`/api/containers?errors_since=<time>` says for each container how many of its stored lines since that time are errors, by the rule above ([ADR 0082](adr/0082-count-errors-in-memory.md)). The store keeps no mark with a line, so counting means reading lines. To read few of them:

- **One small record per container**, in memory only: the number of error lines in each of 26 hours (the current one, the 24 before it, and one ahead for clocks that differ). A stored line is added to its record.
- **Filling.** When the hub starts, and then every minute for containers without a record, it reads the last day of lines, newest first, in short steps, so lines are stored meanwhile.
- **A request** adds up the whole hours from the record and reads only what they don't cover: the part of an hour after `errors_since`, lines older than the record, and lines of hours still to come. A time on a whole hour is the cheapest.
- **Deleting.** An hour that lost lines leaves the record, and what is left of it is read from the store. So the count is of the error lines the store still holds.
- **Clocks.** The record moves with the hub's clock. It is filled again when the clock goes back by an hour or more, or when an hour comes in that already has error lines from a clock that runs ahead.
- **Not known yet.** A request reads for about half a second at most. A container it could not finish has `"errors": null`, never a part of the number: ask again. This can happen just after a start of a busy hub, or for a time long ago.

The page shows the counts as marks on its containers (see [`web`](#web-the-page)). It asks every 30 seconds, which is enough: there is no stream that announces errors.

Try it, on a hub without a password (with one, add the session cookie):

```
curl 'http://127.0.0.1:7071/api/containers?errors_since=2026-12-24T00:00:00Z'
curl 'http://127.0.0.1:7071/api/lines?container=<name>&errors=only&order=newest'
```

## `cmd/agent`: the program on the VPS

- **Does:** parses flags, then follows containers and sends their lines to a sink. `agent [-hub address [-key-file path [-token-file path]]] [-host name] [container-name-or-id]`. `-host` is the name of this Docker host, sent on every line; without it the agent asks the Docker daemon for its name once, at start (if that fails it exits 1 with `agent: docker system info: ...`). Once enrolled, the host is the one saved in the key file and Docker is not asked; a different `-host` exits 2. With `-key-file` the link is encrypted (TLS 1.3, pinned to the hub's certificate): if the file exists the agent uses its key; if not it needs a join token from `hub token`, read from `-token-file` or `LOGS_AGGREGATOR_TOKEN` (the file wins; never from a command-line value), swaps it for its own key with `hub.Enroll`, and saves the key (mode 0600) before it sends anything. It checks that the key file's folder is writable first, so a bad path does not waste the token. A refused agent exits 1 with one line saying why. With no container argument it watches every container, including ones started later: with `-hub` through `watch.RunFrom`, which asks the hub where to resume each container (ADR 0046), and without it through `watch.Run`. With one argument it runs `follow.FollowFrom` for that container, with the hub's answer where to resume (ADR 0053) when `-hub` is set, and from the start otherwise. Without `-hub` the sink is a printer on stdout; with `-hub` it connects to the hub in the background and waits for it if it is away (a refusal at any time ends the agent with exit code 1; only a first enrolment still needs the hub at once). After a normal end (a single container stopped) it waits until the hub has confirmed every line. SIGINT and SIGTERM stop it cleanly.
- **Receives:** command-line flags and arguments, the `DOCKER_HOST` environment variable (through `dockerlogs`) and `LOGS_AGGREGATOR_TOKEN`.
- **Hands on:** a `logline.Sink` and a `dockerlogs.Source` to `watch` or `follow`; its exit code.
- **Files:** `cmd/agent/main.go`, `cmd/agent/main_test.go`.
- **Worth knowing:** without `-key-file`, a `-hub` address that is not loopback is refused with exit code 2 ("is not a loopback address; pass -key-file to encrypt the link"); with it any address is accepted. Exit 2 also for `-key-file` without `-hub`, a token source with `-hub` but no `-key-file`, and no key file and no token. A damaged key file exits 1 and is never enrolled over. The agent needs the Docker socket, which amounts to root on the server, and mounting it `:ro` does not change that (ADR 0002).

## `internal/dockerlogs`: the Docker Engine, as the agent sees it

- **Does:** wraps the Docker SDK client. `New()` builds it from the environment (`DOCKER_HOST`) with API version negotiation. It offers six calls: the container's info (`ContainerInspect`: name, full ID, the image as the operator named it, and the two Compose labels, and nothing else), the daemon's name (`Info`), its log stream (`ContainerLogs`: stdout, stderr, following, timestamps, from a given time), the IDs of running containers (`ContainerList`), the IDs of stopped ones (`ContainerList` with `All` and a `status` filter of `exited` and `dead`), and a stream of container start events (`Events`, filtered to type `container`, event `start`).
- **Receives:** a container name or ID and a `since` time; the Engine's answers.
- **Hands on:** the log stream as a reader of framed bytes, the container info (name with its leading `/` removed, ID, image, Compose project and service), the daemon's name, container IDs, and start events as IDs.
- **Files:** `internal/dockerlogs/dockerlogs.go`, `internal/dockerlogs/dockerlogs_test.go`.
- **Worth knowing:** this is the only package that imports the Docker SDK, and all six calls are read endpoints. The socket is still root (ADR 0002). TTY containers are not covered.

## `internal/watch`: every container, including later ones

- **Does:** `Run` follows each running container and each container that starts later, and reads each stopped container once at start, from its first line (the hub skips what it already holds, ADR 0035). A read error on a stopped container is written once and not retried, because it is not running. It subscribes to start events before it lists the running and the stopped containers, so a container that starts in between is not missed; a container in both lists is opened once. It starts one goroutine per container, which inspects the container and calls `follow.Stream`: the first time in a run, from the time the hub's `Resume` answer gives minus one second (`RunFrom` only; from the start when the hub has no answer, and always from the start in `Run`); later, from the saved `follow.Position`. `RunFrom` takes a `Resumer`, whose error goes through the same retry as a failed `Inspect`, and a start event that arrives during the question is honoured when the follower ends. A start event for a container that is still being followed makes `watch` reopen it when the current follower ends; a container not being followed is reopened straight away from its saved position. Positions are kept for the life of `Run`. A follower that ends with an error tries again from its saved position, but only while the container is still running: Docker is asked again before each try, and the waits are 250 ms, doubling to 15 s (as for the hub link, ADR 0035). A start event during a wait opens the container at once. A clean end is not retried.
- **Receives:** a source (the log source plus `Running`, `Stopped` and `Starts`), a sink, and two writers for messages and errors.
- **Hands on:** each line to the sink, one `container "<name>" stopped` message per ended follower to the agent's own output, and per-container errors to its error writer. One error message is written per run of failures, not one per try; a try that sent a line starts a new run. If listing stopped containers fails, `Run` returns `listing stopped containers: ...`; if the event stream fails, it returns `docker events: ...`.
- **Files:** `internal/watch/watch.go`, `internal/watch/watch_test.go`.
- **Worth knowing:** one mutex covers the two message writers only; the sink is not under it, so a `Send` that blocks (a hub client at its limit) does not stop the loop that handles start events. A sink must be safe for concurrent use. The "stopped" messages and errors go to the agent's own stdout and stderr, never to the hub.

## `internal/follow`: one container, one position

- **Does:** `Stream` opens a container's logs from a time, splits them into lines, cuts the timestamp, skips what was already sent (lines before `from.Time`, and the first `from.Seen` lines stamped exactly `from.Time`), and sends each remaining line to the sink with one `Send`. `FollowFrom` is the single-container mode: it inspects the container, asks its `Resumer` once (when there is one) where to resume, reads from `ResumePosition` of the answer (the answer minus `ResumeMargin`, one second; the start when the answer is the zero time), and writes `container "<arg>" stopped` when the stream ends. `Follow` is `FollowFrom` with no resumer: it starts from an empty position.
- **Receives:** a log source, a container, its `logline.ContainerInfo`, a `Position`, and a sink.
- **Hands on:** `logline.Line` values to the sink, and the `Position` it reached when it returns.
- **Files:** `internal/follow/follow.go`, `internal/follow/follow_test.go`.
- **Worth knowing:** `Position` is `{Time, Seen}`: the latest Docker timestamp sent, and how many sent lines carried exactly that timestamp. It closes the log reader when its context is done.

## `internal/logstream`: Docker's framed log stream

- **Does:** `Split` reads Docker's frames (an 8-byte header: byte 0 is the stream, bytes 4 to 7 are the big-endian length) and emits each complete line without its newline as soon as it is complete. A partial last line is emitted at a clean end of stream. Stream byte 0 counts as stdout, and a byte above 2 is an error. `CutTimestamp` cuts a line at its first space and parses the front as an RFC 3339 time with nanoseconds.
- **Receives:** a reader of frames.
- **Hands on:** `(Stream, line)` pairs through a callback, where `Stream` is `Stdout` (1) or `Stderr` (2); the parsed time and the rest of the line.
- **Files:** `internal/logstream/logstream.go`, `internal/logstream/logstream_test.go`.

## `internal/logline`: the line, and where it goes

- **Does:** defines `Line` (the fields `Time`, `Stream` and `Text`, the name in `Container`, and the label and attributes `Host`, `ContainerID`, `Image`, `ComposeProject`, `ComposeService` of ADR 0018, which travel on the wire; empty means unknown; and `Occurrence`, which travels on the wire but is not stored: 1 for the first of several identical lines, 0 for unknown), `ErrRefused` (a line that can never be stored), `ContainerInfo` (name, ID, image, Compose project and service of one container), the `Sink` interface (`Send(Line) error`), `Format`, `Printer`, and `IsError` (see [Which lines count as errors](#which-lines-count-as-errors)). `Format` renders `<time in UTC with 9 fractional digits> <container> [<stream>] <text>` and a newline. `Printer` writes each line with one locked `Write`.
- **Receives:** lines, from `follow` on the agent and from `internal/hub` on the hub (which hands them to `internal/store`).
- **Hands on:** formatted text to an `io.Writer`: the agent's stdout without `-hub`, and the output of `hub query`.
- **Files:** `internal/logline/logline.go`, `internal/logline/iserror.go`, `internal/logline/logline_test.go`, `internal/logline/iserror_test.go`.

## `internal/hub`: both ends of the agent-to-hub link

- **Does:** holds the gRPC client the agent uses (`Dial`, `DialTLS`, `Enroll`, `Client.Send`, `Client.Resume`, `Client.Close`), the gRPC server the hub runs (`Serve`, `ServeTLS`, `Server.Push`, `Server.Enroll`, `Server.Resume`), the conversion between `logline.Line` and the protobuf `Line` (`ToProto`, `FromProto`), and `IsLoopback`. `Dial` and `DialTLS` return a `Client` at once and connect in the background, with a fresh `Deliver` stream per try (see "When the hub goes away"); `DialTLS` pins the hub's certificate to a fingerprint (checked again on every try), sends the agent's key as per-RPC credentials (gRPC refuses to send them without TLS), and treats `Unauthenticated` or a wrong certificate as final: it calls `onRefused` once and then `Send`, `Drain` and `Err` return `hub at <addr> refused this agent: <reason>`. `Enroll` swaps a join token's secret for an agent key over the same pinned connection. `Send` keeps the line and returns; `Drain` waits until the hub has confirmed every kept line; `Close` waits up to 500 ms for that if connected. `Server.Deliver` sends `Ack{0}` when it accepts a stream, then an `Ack` with the count of handled lines after the sink has them (a busy stream gets fewer acks than lines), and sends a final ack before it ends the stream with an error, so the agent knows which line was refused; it ends with `InvalidArgument` for a line that does not convert or that the sink refuses with `ErrRefused`, and `Internal` for another sink failure. The hub keeps gRPC's 4 MiB message limit and allows keepalive pings every 10 s. `Server.Push` (for older agents) receives lines in a loop, converts each, and hands it to its sink; at the end of the stream it replies `PushReply`. It ends the stream with `InvalidArgument` for a line with no valid time or an unknown stream, and with `Internal` if the sink fails. `Serve` is plaintext, answers `Enroll` with an error (no key is ever given out over plaintext) and stops without waiting for open streams when its context ends. `ServeTLS` serves over TLS 1.3 with the hub's certificate; there `Push` and `Deliver` read the key from the `authorization` metadata, looks the agent up by the hash of its key (a wrong key and an unknown agent are one query and one answer), (`Push` sends an empty header to say "accepted", `Deliver` its opening ack) and sets the agent's host on every line, whatever the line says. A refusal writes exactly one `hub: refused agent at <peer>: <reason>` line; a store failure tells the agent only `internal error`.
- **Receives:** on the agent, lines from `follow`; on the hub, lines from the gRPC stream.
- **Hands on:** on the agent, `Hub.Deliver` messages; on the hub, `logline.Line` values to a sink.
- **Files:** `internal/hub/client.go`, `internal/hub/convert.go`, `internal/hub/server.go`, `internal/hub/hub_test.go`.
- **Worth knowing:** `IsLoopback` accepts only `host:port` with `localhost` or a loopback IP. It lives in `client.go`, but both binaries call it. Without TLS the link is plaintext, so it is only safe on loopback; do not read the loopback rule as permission to expose it. With TLS the gRPC port can face a network, but it is still not meant to be published: strangers can reach the handshake and `Enroll`, each refused try writes one line, and there is no rate limit. A hub that closes the stream on a bad line makes the agent drop that one line and go on; a lost connection makes it reconnect.

## `internal/enroll`: who is who on the link

- **Does:** [ADR 0036](adr/0036-enrol-agents-with-join-token-and-pinned-certificate.md). `NewToken`/`ParseToken` make and read join tokens (`lagg1.<43 base64url characters>.<64 hex characters>`: the secret and the hub certificate's fingerprint). `NewKey` makes an agent key (32 random bytes, base64url). `Hash` is SHA-256 of a secret as sent; the store keeps only hashes. `LoadOrCreateCert`/`LoadCert` handle the hub's one PEM file (ECDSA P-256, self-signed, year 9999, written to a temporary file, synced and renamed, mode 0600). `PinnedConfig` is the agent's TLS config: TLS 1.3, and it accepts only the certificate with the fingerprint it holds. `LoadCredential`/`SaveCredential`/`CheckWritable` handle the agent's key file (JSON: key, hub fingerprint, host). The `Err...` values are the refusals.
- **Receives:** nothing from the network; it is called by `cmd/hub`, `cmd/agent`, `internal/hub` and `internal/store`.
- **Hands on:** tokens, keys, hashes, a `tls.Certificate`, a `*tls.Config`.
- **Files:** `internal/enroll/enroll.go`, `internal/enroll/cert.go`, `internal/enroll/credential.go`, `internal/enroll/enroll_test.go`.
- **Worth knowing:** `PinnedConfig` is the only place that sets `InsecureSkipVerify`, and it sets `VerifyConnection` beside it: names, dates and authorities are not checked, because the fingerprint names one certificate, and the handshake still proves the hub holds its key. No error here quotes a token or key. The agent's key file, the hub's TLS file and the store are the files to guard.

## `proto/logsv1`: the contract between agent and hub

- **Does:** defines the wire format in `logs.proto`, package `logsaggregator.v1`: `enum Stream` (`UNSPECIFIED`, `STDOUT`, `STDERR`), `message Line` (`time`, `container`, `stream`, `text` as bytes, and `host`, `container_id`, `image`, `compose_project`, `compose_service`, fields 5 to 9, and `occurrence`, field 10), an empty `PushReply`, `EnrollRequest` (`token_secret`, `host`), `EnrollReply` (`agent_key`), and `message Ack` (`lines`, the count of lines of a `Deliver` stream the hub has handled), `ResumeRequest` (`container`, `container_id`, `host`) and `ResumeReply` (`time`, unset when the hub has no answer), and `service Hub` with four calls, `Push(stream Line) returns (PushReply)` (for older agents), `Deliver(stream Line) returns (stream Ack)`, `Enroll(EnrollRequest) returns (EnrollReply)` and `Resume(ResumeRequest) returns (ResumeReply)`.
- **Receives:** nothing at run time; it is a schema.
- **Hands on:** generated Go types and gRPC stubs, used by `internal/hub`.
- **Files:** `proto/logsv1/logs.proto`, `proto/logsv1/logs.pb.go`, `proto/logsv1/logs_grpc.pb.go`, `proto/logsv1/doc.go`.
- **Worth knowing:** the generated files are committed; `protoc` is needed only to regenerate them (the command is in `doc.go`). Field numbers are never reused.

## `internal/store`: lines, join tokens and agents in one SQLite file

- **Does:** `Open` opens (or creates, mode 0600) the file and its schema (version 2: a version 1 file gets the two new tables on first open, lines untouched; an older hub refuses the upgraded file, so keep a copy to go back). `Append` stores lines in one transaction, skipping a line whose occurrence is above 0 when the store already holds that many lines with the same host, container, container ID, time, stream and text (ADR 0035; occurrence 0 is stored without a check); an invalid time or stream makes the error wrap `logline.ErrRefused`; `Send` stores one the same way and makes `Store` a `logline.Sink`. `Add` does the same and returns the line's id, or 0 for a repeat; while the store is open no id is given twice, also not after its line was deleted (after a restart SQLite may use it again). `LastID` is the highest id so far, and `After(host, container, after, upTo, n, size)` returns lines between two ids in the order they were stored, and the id up to which these are all. It stops after `n` lines, or with the line that brings their text to `size` bytes. `Last` returns the last N lines of a container, oldest first. `Latest(host, container, containerID)` returns the time of the newest line of that container on that host, but only when that line has that container ID (ADR 0046); with no lines, another ID or an empty ID it says no. It is one seek on the `(container, host, ts, id)` index. `Containers(host)` lists each `(host, container)` pair that has lines, ordered by container then host; an empty host means every host. `Between(host, container, start, end, after, n)` returns at most `n` lines with `start <= time < end`, oldest first, ordered by time and then stored order; a zero start or end means no bound. It returns a `Cursor` (`TS` in Unix nanoseconds and the row `ID` of the last line returned); pass it back as `after` for the next page, and the zero `Cursor` for the first. A page also ends with the line that brings its text to 4 MiB (`PageBytes`); `Full(lines, n)` says whether a page ended early for either reason, so that there may be more. `BetweenNewest(host, container, start, end, before, n)` takes the same arguments and returns the lines newest first (descending time, then descending stored order); the `Cursor` it returns is the position of the last, oldest, line, and passed back as `before` it gives the lines just before it; the zero `Cursor` starts from the end. It walks the same index backwards, so a page does not read the range. `Search(host, container, text, start, end, before, n)` returns at most `n` lines whose text contains `text`, newest first, for one container or all; see [How a search reads the lines](#how-a-search-reads-the-lines). `Errors(host, container, text, start, end, at, n, newest)` reads the same way and returns only the lines that `logline.IsError` accepts, newest or oldest first, with the text as a further filter unless it is empty. `ErrorsSince(host, since)` gives the number of error lines of each pair since a time, or says that it is not known yet, and `CountErrors` fills the records it works from; see [How errors are counted](#how-errors-are-counted). `DeleteBefore(cutoff)` deletes every line with a time before `cutoff` (a line exactly at it stays) and returns how many went, including the count so far when it returns an error. It lists the pairs with `Containers`, then deletes each pair's old lines through the index, at most 1,000 per statement, each statement on its own, so `Send` runs between batches. For agents (ADR 0036), all taking hashes and never secrets: `AddToken` records a join token; `Enroll` spends it and adds the agent in one transaction that starts with the `UPDATE`, so of many callers one wins, and a token refused because the host already has an agent stays usable; `AgentHost` finds an agent by its key hash in one query; `RevokeAgent` shuts out a host's agent.
- **Receives:** lines from `internal/live` (through `Add`), the agent calls from `internal/hub` and `cmd/hub`, and read calls from `cmd/hub`.
- **Hands on:** `logline.Line` values, `Container` pairs and a `Cursor`.
- **Files:** `internal/store/store.go`, `internal/store/search.go`, `internal/store/errors.go`, `internal/store/agents.go`, `internal/store/store_test.go`, `internal/store/search_test.go`, `internal/store/errors_test.go`, `internal/store/agents_test.go`.
- **Worth knowing:** the lines live in one table with one index, `lines_container_host_ts` on `(container, host, ts, id)`, next to the tables `join_tokens` (hash, created, expires, used) and `agents` (key hash, host, enrolled, revoked; one active agent per host); `TestQueryPlans` checks that every statement that `Containers`, `Between`, `BetweenNewest`, `Search`, `Errors`, `ErrorsSince` and `CountErrors` use to walk the lines is a `SEARCH` on it, seeking on `container` and `host` separately (`Search` and `Errors` then read the other columns of each line they found by its row id, which `TestSearchLinePlan` checks). `Containers` jumps from one pair to the next with those seeks instead of reading every line. `Between` with an empty host reads each host's lines in index order and merges them, so up to one page per host is held in memory. The store has one connection, so each result is closed before the next query. A line stored during paging with a time before the cursor is not returned by that run. In the other direction, a line stored during a `BetweenNewest` run that sorts after its cursor (a newer time, or the cursor's time with a higher id) is not returned by that run, and a late line with an older time is. `internal/webapi` calls `Containers`, `Between`, `BetweenNewest`, `Search`, `Errors` and `ErrorsSince`; the hub calls `CountErrors`, and its clean-up calls `Containers`, `DeleteBefore`, `Used` and `DeleteOldest`. Storing lines, a step that fills a record and a batch of a delete take one lock, so the records match the file. Before each batch, `DeleteOldest` reads the newest time per pair among the lines about to go, when there are records. `Used` returns the bytes of the file in use (pages minus free pages, times the page size; the `-wal` file is not counted). `DeleteOldest(ctx, max)` deletes the lines stored first, 1,000 at a time and across all containers, until `Used` is at most `max` or no line is left; it reads the table in rowid order with no index (ADR 0043). Neither delete shrinks the file: SQLite keeps the freed pages and reuses them, so the file levels off near the most it has held at once. To shrink a file that grew large, stop the hub and run SQLite's `VACUUM` on it, which needs free disk for a second copy. Deleted text can stay readable in the file's free pages until new lines overwrite it.

### How a search reads the lines

There is no text index ([ADR 0077](adr/0077-search-lines-by-reading-them.md)). `Search` reads the lines in its time range, newest first, and compares each one with the text, byte by byte, ignoring case for the letters A to Z only. No character is a wildcard. `Errors` reads in the same steps, also oldest first, and judges each line with `logline.IsError`; what follows holds for both.

- **In short steps.** A step reads the next lines of one container on one host, through the index: at most 1,000 lines, or up to the line with which their text reaches 256 KiB. It keeps the matches and closes its query, so a line that waits to be stored gets the connection before the next step.
- **In order.** Each container has its own place. The next step is always for the container whose unread lines are the newest, so no unread line is newer than a match that a page returns.
- **A page ends** at `limit` lines, at 4 MiB of text, or after about 2 seconds, but not before every container that has lines left has had a step. A page that ends on time can hold few lines, or none.
- **Going on.** While `next` is not null there may be more, however many lines the page holds. `next` is the last line returned, or the place up to which everything was searched. Each page starts again from there, so it can read some lines a second time.
- **The other columns** of a match are read at the end, one short query per line. A line deleted meanwhile is left out.

Try it, on a hub without a password (with one, add the session cookie):

```
curl -G 'http://127.0.0.1:7071/api/lines' --data-urlencode 'text=connection refused'
```

If you write the address yourself, encode `text`: a space as `%20`, and a `+` as `%2B`, because a plain `+` in a query string means a space.

## `internal/live`: new lines, on their way to the open tabs

- **Does:** `Tail` is the sink of the hub's server ([ADR 0032](adr/0032-stream-live-lines-over-sse.md)). `Send` stores a line and then puts it in the queue of every `Watcher` of its container. `Join` adds a watcher, which is one open tab, and `Leave` removes it. `Take` gives the next batch (up to 500 lines or 256 KiB) and the position it reaches. `Missed` reads from the store what a tab missed. `Latest` passes an agent's question on to the store.
- **Receives:** lines from `internal/hub`.
- **Hands on:** each line to `internal/store`, and to the streams of `internal/webapi`.
- **Files:** `internal/live/live.go`, `internal/live/live_test.go`.
- **Worth knowing:** `internal/hub` looks for `Latest` on its sink (`hub.Positions`) and does without it in silence, and every agent that restarts would then read its old lines again. `cmd/hub` has a line that does not compile without it, and `TestLiveKeepsResume` checks it on both links. A line that is stored without `Tail` reaches no tab. The lock on the queues is held only to add or take lines, never while the store or a browser is at work.

## `internal/webauth`: the password and who is logged in

- **Does:** decides whether a browser may read the logs ([ADR 0037](adr/0037-log-in-to-the-hub-with-one-password.md)).
  - **Password file:** `Save` writes one line, `pbkdf2-sha256$600000$<salt>$<hash>`, with mode 0600, and `Load` reads it. The password cannot be read back from it; checking a guess takes 600,000 rounds of SHA-256. `Load` refuses a file that is missing or damaged, or that every user of the machine can read or write. `Save` replaces a password file and no other file.
  - **Sessions:** `Login` gives a browser that knows the password 256 random bits. `Valid` says whether they still count, and `Logout` ends them. `Open` is for a request that stays open: it gives a context that `Logout` ends. They last 30 days from the login, however much they are used. Only their SHA-256 hash is kept, in memory, so a restart of the hub logs every browser out.
  - **Slowing down:** passwords are checked one at a time. After 5 wrong ones in a row the hub looks at no password, not even the right one, for 1 second, then 2, 4, 8, 16 and 30 after each further wrong one. A right password starts the count again.
- **Receives:** the path of the password file from `cmd/hub`, and passwords and sessions from `internal/webapi`.
- **Hands on:** yes, no, or how long to wait. No error holds a password, a hash or a session.
- **Files:** `internal/webauth/password.go` (the file and the hash), `internal/webauth/webauth.go` (sessions and waits), `internal/webauth/webauth_test.go`.
- **Worth knowing:** the waits are for everyone together, because behind a tunnel every visitor has the same address. Someone who keeps guessing can therefore keep you from logging in for as long as they go on. A browser that is already logged in notices nothing.

## `internal/webapi`: the page's files, and stored lines as JSON

- **Does:** serves the web page's files ([ADR 0031](adr/0031-embed-solid-page-in-hub.md)) and a read-only JSON API with `net/http` ([ADR 0030](adr/0030-serve-json-api-over-http.md)). `NewHandler(Reader, tail, auth, errOut)` is the handler; `Serve(ctx, listener, Reader, tail, auth, errOut)` runs it with timeouts and, when `ctx` is done, shuts down within 500 ms and returns nil.
  - `/` gives the page, and a path that names a compiled file, such as `/assets/app.js`, gives that file. Only an exact path matches, so there are no folder listings; anything else is the JSON 404. The files are read from `web.Files()` into memory once, when the handler is made.
  - **The one check:** with a password (`auth` is not nil), every request that is not for a page file needs a session, or it gets 401 `{"error":"log in first"}`. The check stands in `ServeHTTP`, before the handler looks whether the path exists. Only a route marked `public` in the route table passes it, so a route added later is closed unless someone opens it.
  - `GET /api/session` (public): `{"password":true,"logged_in":false,"expired":false}`, which tells the page whether to show the login. `expired` is true when the browser still sends a session that no longer counts: it ran out, or the hub was restarted. After logging out it is false.
  - `POST /api/login` (public), `Content-Type: application/json`, `{"password":"..."}`: 200 and the session cookie; 401 for a wrong password; 429 with `Retry-After` in seconds when the hub is not looking at passwords; 400, 413 or 415 for a request that is not as described.
  - `POST /api/logout` (public): ends the session in the hub and removes the cookie. Without a password neither of these two exists (404).
  - `GET /api/containers`, optional `host`: `{"containers":[{"host":"vps-1","container":"web"}]}`, ordered by container then host. An empty store gives `[]`. With `errors_since` (RFC 3339; an empty value counts as not given) each container also has `errors`, the number of its error lines since then, or `null` when that is not known yet: `{"containers":[{"host":"vps-1","container":"web","errors":3}]}` (see [How errors are counted](#how-errors-are-counted)).
  - `GET /api/lines`: `container` (required, unless `text` is given: then an empty one means every container); `text` (optional; only lines that contain it, ignoring case for the letters A to Z, see [How a search reads the lines](#how-a-search-reads-the-lines); an empty value means no search); `errors` (optional; `only` gives only error lines, with every other parameter; an empty value means no filter, anything else is a 400); `host` (optional, empty means every host); `start` and `end` (RFC 3339, optional, `start <= time < end`; write a `+` offset as `%2B`); `limit` (1 to 1000, default 500); `cursor` (the `next` of the previous page, sent with the other parameters unchanged); `order` (`oldest`, the default, or `newest`; case-sensitive, an empty value means the default). With `text`, lines always come newest first, and `order=oldest` is a 400. Without it, lines come oldest first by default, and newest first with `order=newest` (ADR 0049): then `next` is the position of the oldest line of the page, and the cursor goes back with the other parameters, `order` included, for the lines just before it. A newest-first run does not return a line stored after its first page that sorts after its cursor; start again from the first page to see it. The reply is:
    ```
    {"lines":[{"cursor":"1796565600000000001.42","time":"2026-12-06T14:00:00.000000001Z","host":"vps-1","container":"web",
      "stream":"stdout","error":false,"text":"�� raw","text_base64":"//4gcmF3","container_id":"...",
      "image":"myapp:1.4","compose_project":"shop","compose_service":"web"}],
     "next":"1796565600000000001.42","position":"JX2...QF.57"}
    ```
  - `time` always has 9 fractional digits, in UTC. A page holds at most `limit` lines, and fewer when they are long: it ends with the line that brings its text to 4 MiB. `error` says whether the line reports an error ([Which lines count as errors](#which-lines-count-as-errors)). Without `text` and `errors=only`, `next` is `<ts>.<id>` when the page ended because of `limit` or the 4 MiB, otherwise `null`. A search page, and an errors-only page, also ends after about 2 seconds, and its `next` is `null` only when the whole range has been read: it can hold few lines, or none, and still have a `next`. So only `next` says whether there are more lines, and a full last page can be followed by one empty page. `cursor` is the same for one line, and no two lines share one. `position` says up to where every stored line could be read, for `/api/live`. An unknown container gives `"lines":[]` and `"next":null`.
  - `text` is always valid UTF-8, each invalid byte replaced by `�` (U+FFFD). Only when the stored text is not valid UTF-8, `text_base64` also holds the exact bytes.
  - `GET /api/live`: `container` (required), `host` (as above) and `after` (a `position`; without it, from now on). It answers with Server-Sent Events and does not end by itself ([ADR 0032](adr/0032-stream-live-lines-over-sse.md)). The data of each event is one line of JSON, so no log line can forge an event:
    - `ready`, once: `{"position":"..."}`. The stream works.
    - `lines`: `{"position":"...","lines":[...]}`, lines as in `/api/lines`, in the order they were stored.
    - `beat`, every 15 seconds: `{"position":"..."}`.
    - `reset`: `{"position":"...","reason":"restart"}`, or `"missed"`. The lines since `after` can't be given; the stream goes on from this position.

    Try it: `curl -N 'http://127.0.0.1:7071/api/live?container=<name>'`. The stream ends when the browser goes, the hub stops, the session ends, or the tab falls too far behind. It prints nothing. The server's limit of 30 seconds for an answer holds here for each 64 KiB instead, with no limit for the stream as a whole. A JSON answer has 30 seconds for each 64 KiB too, and 5 minutes in all.
  - Errors are `{"error":"..."}`: 400 for a missing `container` without `text`, `order=oldest` with `text`, an `errors` other than `only`, or a bad time, limit, cursor, order or query string; 403 for a refused request; 404 for an unknown path; 405 (with `Allow`) for a method other than GET and HEAD; 500 with `internal error` for a store error (the cause goes to `errOut` as one `hub: ` line).
- **Receives:** requests from the hub's own page, and `curl`, on the `-web` address; reads from `internal/store` through a `Reader` interface (`Containers`, `Between`, `BetweenNewest`, `Search`, `Errors`, `ErrorsSince`); new lines from `internal/live`.
- **Hands on:** page files and JSON. A page file has its type from a fixed list, a Content-Security-Policy that allows scripts, styles, fonts and connections from the hub only, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, and an `ETag` (the SHA-256 of the file) with `Cache-Control: no-cache`: the browser keeps its copy but asks each time, and gets a short 304 while the file is unchanged. Every other response has `Content-Type: application/json`, `X-Content-Type-Options: nosniff` and `Cache-Control: no-store`. No response has an `Access-Control-` header.
- **Files:** `internal/webapi/webapi.go` (routes, checks and the API), `internal/webapi/live.go` (the live stream), `internal/webapi/login.go` (the session cookie, and the three login routes), `internal/webapi/page.go` (the page's files), and the tests `internal/webapi/webapi_test.go`, `internal/webapi/live_test.go` and `internal/webapi/login_test.go`.
- **Worth knowing:** a request is refused with 403 when the hub has no password and its `Host` (any port) is not `localhost` or a loopback IP, when `Sec-Fetch-Site` is present and is not `same-origin` or `none`, or when `Origin` is present and differs from `Host`. Page files get only the `Host` check, and need no login: they hold no log data, and with the others a link from another site could not open the page. A line stored with no host is listed with `"host":""`, but an empty `host` parameter means every host, so such lines cannot be fetched alone. Nothing logs per request. The cookie, `logs_aggregator_session`, is `HttpOnly` (no script can read it), `SameSite=Strict` (no other site can have it sent) and `Secure` (the browser sends it only over HTTPS), except on `localhost` and loopback addresses, where Safari would refuse a `Secure` one. The hub reads no forwarding header: anyone can send one. A proxy must pass on the `Host` header unchanged, or logging in gives 403 with a message that says so. A request's body is limited to 8 KiB and 10 seconds, and its header to about 64 KiB. Reads and agent writes share the store's one connection.

## `cmd/hub`: the program that receives

- **Does:** listens for agents on `-addr` (default `127.0.0.1:7070`; any address with `-tls-file`) and serves the `Hub` service (with `-tls-file <path>` over TLS, creating the certificate and key in that one file, mode 0600, on first start and reusing it afterwards; a damaged file exits 1), and serves the web page and JSON API of `internal/webapi` on `-web` (default `127.0.0.1:7071`; any address with `-password-file`). With `-password-file <path>` the page asks for the password whose hash is in that file; a missing, damaged or world-readable file exits 1, and an empty path exits 2. When both are bound it writes `hub: listening on <addr>`, `hub: web page on http://<addr>` and whether the login is on to stderr in one write. If either server fails, it stops the other and exits 1; it closes the store only after both have returned. It saves every line to a SQLite file at `-db` (default `logs.db`, created with mode 0600), and writes nothing to stdout. It deletes lines older than `-retention` (`30d` by default; `<n>d` or a Go duration such as `36h`; `0` switches deletion off; ages under 1 hour, negative ages, ages over 36500 days and unreadable values exit with code 2) once after the "listening on" message and then every hour, from one goroutine, so two clean-ups never overlap. With `-max-size <size>` (`0` by default, meaning no limit; whole `MiB` or `GiB`, at least `64MiB`, such as `512MiB` or `5GiB`; anything else exits with code 2) it also deletes the lines stored first while the store's used size is over the limit, at start after the age clean-up, then every minute, and after each hourly age clean-up, from the same goroutine. Each check that deletes lines, or fails, writes one line to stderr: `hub: deleted <n> lines from before <time>` for age, `hub: deleted <n> lines to keep the store under <size>` for size, or `hub: clean-up: <error>` (it tries again at the next check), and nothing when it deletes nothing or the hub is stopping. From another goroutine it fills the error counts ([How errors are counted](#how-errors-are-counted)) at start and then every minute; a pass that fails writes `hub: counting errors: <error>`, and nothing when the hub is stopping. `hub query -container name [-host name] [-since time] [-n count] [-db path]` prints the last N lines (default 100) at or after the time, oldest first. `hub token -tls-file path [-db path]` prints one join token (`lagg1.<secret>.<fingerprint>`) on stdout, works once and for one hour, and says the expiry on stderr; it needs the store and TLS file to exist already and creates neither. `hub revoke [-db path] <host>` shuts that host's agent out from its next connection (an open connection lasts until it ends; restart the hub to end it now). `hub password -password-file path` asks twice for a new password (at least 12 characters) without showing it, and writes its hash to the file. It needs a terminal: it takes no password from a pipe or an argument. A hub that is running keeps the old password until it is restarted.
- **Receives:** the `-addr`, `-web`, `-db`, `-retention`, `-max-size`, `-tls-file` and `-password-file` flags, and lines from agents over gRPC.
- **Hands on:** lines to `internal/live`, which stores them; `hub query` prints them back through `logline.Format`; the web address serves the page and its JSON API.
- **Files:** `cmd/hub/main.go`, `cmd/hub/password.go` (`hub password`), `cmd/hub/main_test.go`, `cmd/hub/password_test.go`.
- **Worth knowing:** without `-tls-file` a non-loopback `-addr` is refused with exit code 2, for the same reason as in the agent. A non-loopback `-web` without `-password-file` is refused with exit code 2 too ([ADR 0037](adr/0037-log-in-to-the-hub-with-one-password.md)). With it the hub still speaks plain HTTP: what stands in front of it must add the encryption. **The first start after upgrading deletes every line older than 30 days**, unless `-retention` is longer or `0` ([ADR 0033](adr/0033-delete-lines-by-age.md)). A line can outlive its age by up to about an hour, and an agent with a hub that restarts resends only the last second before the newest line the hub holds of each container (ADR 0053); lines the hub had already deleted come back only for a container all of whose lines were deleted and they stay until the next clean-up.

## `web`: the page

- **Does:** lists the containers that have stored lines, grouped by host, with a field that finds a container by its name (Cmd+K or Ctrl+K goes to it; it does not look inside lines), searches the stored lines for a text ("Search lines", below), and shows the chosen container's newest 500 lines, oldest at the top, scrolled to the newest. "Load older lines" puts the 500 before them on top and keeps the lines you were reading in place; it goes away when there is nothing older. Times are local; pointing at one shows the exact UTC time with its date.
  - **Time range:** Latest (no limit, the default), 15 min, 1 hour, 24 hours, or Custom with a "From" and a "to". The hub does the choosing: the page sends it a start, and for Custom an end. A preset starts at a whole minute, so "15 min" holds between 15 and 16 minutes and the "Since 13:48" beside it is exact. The start is worked out once, so "Load older lines" stays inside the same range.
  - **Search lines:** the link above the containers opens a screen with a text field, a choice of one container or all, and the time range; "Latest" is called "Any time" there, because a search looks through everything stored. The hub is asked once the typing has paused for 400 ms, or at once on Enter. Matches come newest first, each with its container, and with its host when there is more than one. The hub reads lines rather than looking them up in an index, so a page can end before it has found 100 matches, or any: the screen then says how far back it got, and "Search older lines" goes on. It never goes on by itself, which spares the hub. A new search cancels the one before, and an answer that still arrives for that one is dropped (`search.ts`).
  - **A result in its place:** opening a match shows it in full, with "Show the lines around it". That opens its container at that line, marked and in the middle, with up to 250 lines before it and 250 after; "Load older lines" and "Load newer lines" go on from there. If the line has been deleted meanwhile, the page says so and shows what is left around its time. In the address this is a fourth kind of range, `range=around&at=<cursor>`. Choosing a range, or "Go live", leaves it. The results are kept, so Back shows them at once, without asking the hub again.
  - **Address:** the container and the range are in it (`/?host=vps-1&container=shop-api&range=15m`; Custom adds `from` and `to` in UTC), so a reload keeps both, and a reload of "15 min" means the last 15 minutes from now. Choosing another container keeps the range, except "around a line", which becomes Latest. A search is in the address too (`/?search=timeout&host=vps-1&container=shop-api&range=1h`; without `container` it looks in all), so the text stays in the browser's history, and a proxy in front of the hub may log it: someone who searches for a secret leaves it there. Back goes to the container or the search before, not through the ranges; changing what a search looks for adds no entry either.
  - **Dates:** when the lines are not all from today, a row with the date starts each local day, and the current one stays at the top while you scroll. The footer names the time zone, and both offsets when the clock changed between the first and the last line.
  - **Marks on containers:** a container that logged error lines since you last opened it has a red count beside its name ("999+" above 999), and a screen reader hears "3 new errors". Opening it clears the mark, and so does choosing a range for it; while you follow it live it stays clear. A container that is open but not followed is marked again, because the page has not shown you those lines. The page asks for the counts of all containers with one request every 30 seconds while the tab is visible, and at once when you return to it or open or leave a container. A container that appears meanwhile joins the list. The hub says when it does not know a count yet: the container then shows a grey "?" ("errors not known yet" to a screen reader), or keeps the mark it had. If you open it then, what was logged before the hub's first number counts as seen, and so does an error that arrives in between. The browser remembers the marks, so a phone and a laptop have marks of their own, and a first visit marks the errors of the last 24 hours ([ADR 0083](adr/0083-remember-seen-errors-in-the-browser.md); `marks.ts`).
  - **Error lines:** a line that the hub judges to be an error has a red bar at its left edge and the word "error" before its text, on stdout and stderr alike, also in search results. The word is not selected with the text.
  - **Only errors:** this switch, beside "Wrap lines" and on a phone in a row of its own above the range, shows the error lines alone, in the open container and in the search. The hub does the choosing (`errors=only`). It is part of the address, and stays on when you change the range or the container. A page of errors can bring few lines or none and still have more to read, so beside "Load older lines" the page says how far back the hub has read, and it says that there are no error lines only once the hub has read it all. Lines around one are always shown in full; switching it on there goes to the latest errors.
  - **Wrapping:** "Wrap lines" is on by default. Off, each line takes one row and its end is cut off with "…".
  - **Details of a line:** a click on a line opens it beside the list, or under it when the window is narrower than 1100 px. A divider sets the width, from 340 to 680 px, by mouse or with the arrow keys; the list always keeps the 440 px that the range choices need. A line that is a JSON object or array has a Tree and a Raw view. Up and Down go to the line before and after, and Esc closes; inside the tree and in fields the arrows keep their usual meaning.
  - **Phone layout:** in a window narrower than 760 px the containers are one screen, and a container's lines or the search another. The lines open at the newest one, with the time range in a bar at the bottom (the phone's own picker; Custom shows its fields above it), long lines always wrap, and of the two streams only stderr has a tag. A line opens in a sheet from the bottom. The close button, a swipe down, a tap outside and Back close it. Back or the arrow at the top then returns to the containers, and the range starts at Latest again. In a container reached from a search, the arrow returns to the results instead. A result names its container above its text.
  - **Live:** "Go live" follows the chosen container, at the top right, and beside the range on a phone. The switch says "Live" only once the hub has answered, "Paused" while you read, and "Reconnecting" when the stream is gone. Scrolling up or opening a line pauses: the list then stands still, and a button such as "12 new lines" counts what arrives. The button, or the switch, goes to the newest line and follows again. Choosing another container keeps it on, a reload switches it off, and "Go live" on a Custom range, which has an end, or around a line moves to Latest. While it follows, the list keeps its newest 5,000 lines; "Load older lines" brings the rest. A line that arrives late goes to its place by time. A tab that is out of sight for a minute disconnects, and catches up when you return.
  - **When there is nothing to show:** with an empty store the page shows the two commands that connect an agent, and asks for containers every 5 seconds while that message shows and the tab is visible, so the first container appears without a reload. A range without lines says so, with a button to the latest lines.
  - **When the hub does not answer:** a banner counts down to the next try, after 2, 4, 8 and 16 seconds and then every 30, and "Try now" tries at once. The lines on screen stay, and the page says that they were loaded before the connection dropped. When the hub is back, the request that failed is finished and the banner goes. While following, the banner adds that the lines stored meanwhile will load.
  - **Login:** when the hub has a password, the page shows the login before anything else and keeps the address, so you land where you wanted to be. "Log out" is at the bottom of the sidebar, and at the top of the phone's container list. When the login ends while the page is open, the login comes back, and the container, the range, the lines and your place in them are still there afterwards. Logging out drops the lines, also in the browser's other tabs: at once in one that follows, and in any other when you look at it again. Back after that does not show them either. A hub without a password shows neither.
- **How it gets into the hub:** three steps.
  1. `vp -C web build` compiles `web/src` (TypeScript with Solid's JSX, and Tailwind styles) into plain files in `web/dist`: `index.html`, `assets/app.js`, `assets/app.css`, the fonts, and the licences of the fonts and packages (`licenses.md`: Vite lists the packages with code in `app.js`, and `cssLicense` in `web/vite.config.ts` adds `tw-animate-css`, whose CSS is in `app.css`). The names are fixed.
  2. `web/dist` is committed. `web/embed.go` has a `//go:embed dist` line, so `go build` copies those files into the hub binary. Go code reads them through `web.Files()`.
  3. `internal/webapi` serves them. The browser runs `app.js`, which draws the page and asks the JSON API for data.
- **So:** building or running the hub needs no Node. Changing the page does, and then `web/dist` must be built and committed again. CI's `page` job rebuilds it and fails if it differs.
- **Receives:** JSON from `/api/session`, and from `/api/containers` (with `errors_since` for the marks) and `/api/lines` (`order=newest`, with `start` and `end` for a range, `text` for a search and `errors=only` for error lines; `order=oldest` for the lines after one), and events from `/api/live`.
- **Hands on:** the password to `/api/login`, and the wish to log out to `/api/logout`; otherwise it only reads. "Copy line" puts the line on the clipboard exactly as the hub sent it.
- **Files:** `web/src/App.tsx` (`App` chooses between the login and the logs; `Logs` chooses the layout, and loads the container list), `web/src/components/login.tsx`, `web/src/components/logo.tsx`, `web/src/components/sidebar.tsx`, `web/src/components/log-view.tsx` (one container's lines: loading them, newest or around one line), `web/src/components/line-panels.tsx` (the chosen line: the divider or the sheet for its details, and the keys), `web/src/components/search-view.tsx` (the search screen), `web/src/search.ts` (asks for matches and holds them), `web/src/marks.ts` (asks for the error counts and keeps the marks), `web/src/live.ts` (following: the stream, trying again, and putting lines in their places), `web/src/components/live-switch.tsx` (the switch and the "new lines" button), `web/src/components/range-bar.tsx` (the time range, "Only errors" and "Wrap lines", and the phone's bar), `web/src/components/line-list.tsx` (the list, its date rows and keeping your place in it), `web/src/components/line-details.tsx` (one line in full; it fills whatever box it is put in), `web/src/json-line.ts` (reads a line as JSON, says when a tree of it cannot be exact, and makes the tree's rows), `web/src/components/message.tsx` (plain messages and errors), `web/src/components/no-logs.tsx` (the commands that connect an agent), `web/src/components/connection-banner.tsx` and `web/src/connection.ts` (the banner, the retries behind it, and the requests that wait for a login), `web/src/media.ts` (is the window at least this wide), `web/src/api.ts` (every call to the hub), `web/src/address.ts` (the chosen container or search and the range in the address, and what Back does), `web/src/time.ts` (UTC to local time, days and ranges), `web/src/styles.css` (fonts, colours, the library's theme), `web/src/components/ui/` and `web/src/lib/utils.ts` (copied from the owner's component library, https://solidui-components.pages.dev), `web/src/fonts/`, `web/embed.go`, `web/vite.config.ts` (build, tests, format and lint), and the tests beside the source.
- **Worth knowing:** log text is untrusted. Solid writes it as a text node, lint refuses the usual ways to write HTML, and the security policy stops any script that is not the hub's own. Lint refuses, in every file, `innerHTML` (as a JSX attribute, or as a property that is set or read), the properties `outerHTML` and `insertAdjacentHTML`, and `document.write` and `document.writeln`. Outside `api.ts` it also refuses `fetch`, `XMLHttpRequest`, `WebSocket` and `EventSource`, by name or through `window`, `globalThis` or `self`. These rules match names, so they catch mistakes, not every detour: `window.document.write(…)`, `Object.assign(el, { innerHTML: … })` and a spread of `{ innerHTML: … }` in JSX all pass. The policy also blocks `<style>` elements made while the page runs. The library's splitter, drawer, segment group, checkbox and JSON tree work under it unchanged. While you drag the divider, the browser's console reports a blocked inline style: that is the splitter asking for a resize cursor over the whole page, and `.resizing` in `styles.css` gives that cursor instead. Each choice of a container makes a new `LogView`, and each choice of a range starts its loading again; both cancel the requests before them, so a late answer cannot show under another container or range.
  - **A JSON tree is not always the line.** JavaScript rounds long numbers (`12345678901234567890` becomes `12345678901234567000`), keeps only the last of two keys with the same name, moves keys that look like numbers to the front, and drops the sign of `-0`. `json-line.ts` finds all four in the text itself, and the panel then says so and points to Raw. Raw and "Copy line" never go through the parser.
  - **The tree's rows are ours.** Ark UI can make them from a value, but it adds a "length" row to every array, stops after 20 levels and redraws a key named `stack`. So `json-line.ts` makes the rows and the component only draws them, branch by branch as they are opened. An array of more than 100 items is split into group rows of 100, such as "0…99", and only the first group starts open. In headless Chrome on a Mac, a line that is an array of 20,000 small objects opens in about 0.23 s, and opening another of its groups takes about 0.3 s. Objects are not split: one with 5,000 keys takes about 0.6 s. JSON the tree cannot draw is shown as text, with a note.
  - **Keeping your place.** When the rows change height (the panel opens, the divider moves, wrapping changes, older lines arrive), `LineList` puts the chosen line back where it was if you could see it, and otherwise the first line you could see. A list that opened at the newest line stays at the bottom while it is there; one that opened at the top, or around a line, never sticks to the bottom. The keyboard focus follows the same idea: Tab, and Esc after you scrolled away from the chosen line, go to a line whose time is in view, not behind the header. The open line always gets the focus itself, also when its time is out of view, for example behind the header after the window got wider. The list scrolls for the focus only when the keyboard focus reaches such a line, or one that fills the whole view. When the page replaces the lines by itself, the focus goes to the same line in the new list, or else to the list, or without a list to the live switch. The API cannot ask for lines that have no host name alone, so that entry shows the container's lines from every host, and says so.
  - **One page, three layouts.** Under 760 px, from 760 to 1100 px, and wider, the page draws the same `LogView` and `LineList` in different places. Nothing is loaded again when the width changes, and the open line and your place in the list are kept.
  - **Back and the sheet.** While the sheet is open it has an entry of its own in the browser's history, so Back closes it and not the lines. Closing it another way removes that entry. The browser goes back a moment after it is asked to, so `address.ts` holds other changes to the history until then.
  - **Swiping the sheet.** A swipe down on the header, or on content that is at its top, closes the sheet. A swipe that starts on content you have scrolled down only scrolls: without this, one long swipe back to the top also closed the sheet. The drawer blurs the page behind it; `styles.css` removes the blur and keeps a light shade.
  - **How the page knows that the hub is gone.** From a request that gets no answer. The request for the error counts is the exception: when it fails it is dropped without a word, and the next one makes up for it. So an idle page that does not follow shows no banner. A live stream is such a request: it counts as lost when it breaks, or goes silent: before its `ready` event, after 15 seconds, whatever else arrives; after it, after 40 seconds without one byte. A long line that is still arriving keeps it alive (`openLive` in `api.ts` reads the stream with `fetch` for this). A stream that breaks does not say why, so the page then asks `/api/session`: no answer means a lost hub, and "not logged in" means the login. It tries again through `connection.ts` like everything else, so there is one banner and one countdown. A stream that was cut within 5 seconds is not opened again without a wait. A request that hears nothing for 15 seconds gets no answer either, and neither does one that is not complete after 5 minutes (`ask` in `api.ts`): a hub that accepts a request and then says nothing would otherwise leave the page waiting for ever. One case shows no banner. A browser opens about six connections to one address over plain HTTP, and each tab that follows holds one, so a request can hear nothing only because it is still waiting for a connection. So while this tab's stream is connected, a request that has heard nothing at all, not even the start of an answer, is made again every 2 seconds after it gives up, without a banner. A tab without a connected stream still shows the banner. The error counts are still asked for meanwhile, and may be up to 30 seconds late. A request that the page cancels itself, such as when you choose another container, counts as neither. A proxy or tunnel in front of the hub answers for it while it is stopped, so a 502, 503, 504 or 520 to 530 (Cloudflare's own) counts as no answer too, unless its body is the hub's own `{"error": ...}` (`readJson` in `api.ts`). Any other answer that is an error, such as a 500, is shown as that error and is not tried again.

  - **A 401 is not a lost connection.** `connection.ts` keeps a request that the hub refused for want of a login, and makes it again after the login. There is no banner and no countdown. The page behind the login stays in place but is `invisible`, because hiding it any other way would lose your place in the list. This protects nothing by itself: the hub gives out no data without a session.
  - **No password over plain HTTP.** When the page came over `http://` from another machine, the login says so, and its field and button are off (`isExposed` in `address.ts`). `logIn` in `api.ts` refuses too.
  - **The login is sent by `fetch`.** The security policy has `form-action 'none'`, so the browser itself sends no form. It is still a real form with the usual `autocomplete` names, so that password managers can fill it.

## Dependencies

Five direct Go dependencies, each chosen in an ADR:

- `github.com/moby/moby/client` (the Docker SDK): [ADR 0002](adr/0002-read-logs-through-docker-engine-sdk.md).
- `golang.org/x/term` (from the Go team; reads a password from the terminal without showing it): [ADR 0037](adr/0037-log-in-to-the-hub-with-one-password.md). It needs only `golang.org/x/sys`, which was already there.
- `google.golang.org/grpc`: [ADR 0007](adr/0007-stream-lines-to-hub-over-grpc.md).
- `google.golang.org/protobuf`: [ADR 0007](adr/0007-stream-lines-to-hub-over-grpc.md).
- `modernc.org/sqlite` (SQLite translated to Go, no cgo): [ADR 0008](adr/0008-store-lines-in-sqlite.md).

The page has its own npm packages, listed in `web/package.json` with exact versions ([ADR 0031](adr/0031-embed-solid-page-in-hub.md)). They are needed only to change the page. `web/pnpm-workspace.yaml` stops every package from running scripts when it is installed.

| Package | What it is for | Its code is in the compiled page |
|---|---|---|
| `solid-js` (1.x) | The framework: components, and updating the page when data changes | Yes |
| `@ark-ui/solid` | The behaviour under the library's components, such as focus and keys | Yes, the parts used |
| `lucide-solid` | Icons | Yes, the icons used |
| `clsx`, `tailwind-merge`, `class-variance-authority` | Put CSS class names together in the library's components | Yes |
| `tailwindcss`, `@tailwindcss/vite`, `tw-animate-css` | Make the CSS from the class names used in the source | Only the CSS |
| `vite-plus`, `vite` (the build paired with it) | The `vp` command: build, test, format, lint and the development server | No |
| `vite-plugin-solid` | Compiles Solid's JSX | No |
| `typescript` | Type checks | No |
| `eslint-plugin-solid` | Lint rules for Solid, including the ban on `innerHTML` in JSX | No |
| `jsdom`, `@solidjs/testing-library` | Run the page's tests without a browser | No |

`go.mod` lists 31 indirect modules. Measured with `go mod why -m <module>`: 19 arrive with the Docker SDK, 3 with gRPC (`golang.org/x/net`, `golang.org/x/text`, `google.golang.org/genproto/googleapis/rpc`) and 9 with `modernc.org/sqlite` (`github.com/dustin/go-humanize`, `github.com/google/uuid`, `github.com/mattn/go-isatty`, `github.com/ncruces/go-strftime`, `github.com/remyoudompheng/bigfft`, `golang.org/x/sys`, `modernc.org/libc`, `modernc.org/mathutil`, `modernc.org/memory`). Some are needed by several trees; each is counted once, under the one `go mod why` names. For example `golang.org/x/sys` is also required by several Docker SDK modules.

Third-party modules each binary links, on Linux: the agent links 25 and the hub links 14. `github.com/Microsoft/go-winio` is in `go.mod` but the agent does not link it on Linux, because it is Windows-only. The hub links no Docker code; only the hub links the SQLite driver.

To measure again:

```
for m in $(awk '/\/\/ indirect/{print $1}' go.mod); do echo "$m: $(go mod why -m $m | sed -n '2,3p' | tr '\n' ' ')"; done
GOOS=linux go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}' ./cmd/agent | sort -u | grep -c .
GOOS=linux go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}' ./cmd/hub | sort -u | grep -c .
GOOS=linux go list -deps ./cmd/agent | grep winio
```

## Sizes and their budgets

CI's `sizes` job measures what a release ships, on every pull request and every push to `main`, and fails when a number is over its budget. Eight numbers, all in bytes, for linux/amd64:

| Number | What it is |
|---|---|
| `hub_binary`, `agent_binary` | The program inside each image |
| `hub_image`, `agent_image` | Each image's compressed size, its config and layers: what a server downloads |
| `page_total` | Every file in `web/dist`, uncompressed |
| `page_app_js`, `page_app_css`, `page_fonts` | The page's script, its style file and its fonts, uncompressed |

The images are built from the `Dockerfile`, as the release builds them, with `v0.0.0` as the version. The budgets are in `budgets.json`, under `size_bytes`. Each is a measured size plus 10%, rounded up to the next 1,000 bytes. The job's table, also in the run's summary, shows every number, its budget and its change from `main` (for a pull request, from the branch it targets), so small increases are seen before they reach the budget.

To measure on your machine you need Go, and Docker with a buildx builder that can write OCI output (`docker buildx create --use` makes one):

```
go run ./tools/sizes
```

To compare with `main` too, give it a second checkout:

```
git worktree add --detach ../main-to-compare main
go run ./tools/sizes -base ../main-to-compare
git worktree remove ../main-to-compare
```

**Raising a budget** is a changed line in `budgets.json`, so a reviewer sees it in the pull request. Say there why the growth is worth it.

[ADR 0031](adr/0031-embed-solid-page-in-hub.md)'s rule still stands: a compiled script over 1 MB is a reason to revisit that decision. The `app.js` budget is reached long before it.

## How it runs on a server

Two containers on one server, from `deploy/compose.yaml` ([ADR 0017](adr/0017-deploy-agent-and-hub.md), [ADR 0038](adr/0038-publish-images-to-github.md)). [DEPLOY.md](DEPLOY.md) is the guide for it.

- **`Dockerfile`** compiles both programs and makes two images, `--target hub` and `--target agent`. Each holds one program, an empty `/data`, and the files of "distroless static", such as CA certificates. `.dockerignore` lists what may get into a build, and nothing else does. The build argument `VERSION` is what `-version` prints (`internal/version`); without it that is `dev`.
- **`deploy/compose.yaml`** starts both at the version in `.env`. Inside its container the hub listens on every address, so that a published port can reach it, and the compose file publishes only the page, on the server's `127.0.0.1:7071`. The agent dials `hub:7070` on a private network of the two, over the encrypted link.
- **Users:** the hub is user 65532. `/data` in its image belongs to that user, and Docker gives a new volume the owner and the mode of the folder it is mounted on. `secrets/hub` on the server has to belong to the same number. The agent is root, as the Docker socket demands.
- **Host name:** the agent asks Docker for the server's name when it enrols, and keeps it in its key file. So a new container goes on with the same history.
- **Commands on a running hub** go through `docker compose exec hub hub query …` (or `token`, `revoke`). Never use `docker compose run` for these: what that prints is a container's log, which the agent collects. That would store a token, or every line of a query again.
- **`.github/workflows/release.yml`** publishes both images when a version tag is pushed, if CI has passed on `main` for the tagged commit. A release refuses a tag that differs from the version in the setup script, or in the guide's link to the update script.
- **`deploy/setup.sh`** does the guide's install steps for that one version. It asks only for the page's password, stops at the first step that fails, and keeps what is already there when it is run again. It does not update.
- **`deploy/update.sh`** updates that folder to a version, or goes back to it ([ADR 0086](adr/0086-update-with-a-script-and-a-store-format-file.md)). It reads `deploy/store-format`, the store's format, at the tag of the running version and of the new one; a test keeps the file equal to `schemaVersion` in `internal/store`. Before a newer format it copies the store to `store-copy`. It takes the running version from the containers' image and not from `.env`, never writes `compose.yaml`, and when a check fails prints the command that goes back.
- **Tests:** CI's `deploy` job runs three tests on Intel/AMD and ARM. **`deploy/test_guide.py`** follows the guide's own commands to install, update and go back by hand, and checks what the guide promises. **`deploy/test_setup.py`** runs the unchanged script, started as the guide says, with stand-ins for `docker`, `curl` and `sudo` in front of the real ones, so that it can also fail or kill each step. **`deploy/test_update.py`** installs the last published release with its real images, updates it to this commit's and goes back, and runs the unchanged update script through its refusals, failures and interruptions.

## Not built yet

Each item names the roadmap phase in [docs/PLAN.md](PLAN.md) that is meant to build it. None of them is designed here.

- In the web page: following several containers in one view.
- For the login: several users, resetting the password by email, and HTTPS in the hub itself are not planned (ADR 0037).
- Rate limits on the gRPC port, key or certificate rotation, and a command that lists agents: not built. A non-loopback address is accepted only with `-tls-file` and `-key-file`. Where the hub runs and how the agent reaches it are decided in [ADR 0017](adr/0017-deploy-agent-and-hub.md): a second container on the same VPS (see "How it runs on a server").
- Saving unsent lines or the agent's position on the agent's disk: not built (ADR 0035 keeps lines in memory only).
- TTY containers: not covered (ADR 0002).

## Try it

```
go run ./cmd/hub -db logs.db
curl -s http://127.0.0.1:7071/api/containers
go run ./cmd/agent -hub 127.0.0.1:7070
go run ./cmd/hub query -container <name> -n 20
```

Then open http://127.0.0.1:7071 to read the same lines in the page. For the phone layout, make the window narrower than 760 px or use the phone view of the browser's developer tools.
