# 0037. Build the login into the hub, with one password for one user

- Status: accepted
- Date: 2026-12-20

## Context
The page shows every log line, and logs can hold secrets, so docs/PLAN.md says the page never faces the internet without a login. Until now the hub refused any web address that is not loopback (ADR 0030). The owner wants to read their logs from a laptop and a phone, through a tunnel to the VPS (ADR 0017). Others may use the project with a different setup, or none, so nothing may depend on what stands in front of the hub. There is one user. Behind a tunnel the hub sees plain HTTP, a public `Host`, and every visitor from the same address.

## Decision
The hub asks for a password itself. With `-password-file`, everything but the page's own files and the login needs a session, and `-web` may be any address. Without it, nothing changes: loopback only.

- **Setting it:** `hub password -password-file <path>` asks twice without showing what is typed, and writes a hash to the file, mode 0600: PBKDF2 from Go's standard library, 600,000 rounds of SHA-256, random salt. The password is never an argument, never stored and never printed. The hub does not start with a file that is missing, damaged, or open to every user of the machine.
- **Sessions:** a login is 256 random bits in a cookie with `HttpOnly`, `SameSite=Strict` and, except on loopback names, `Secure`. The hub keeps only the hash of it, in memory, for 30 days. Logging out ends it in the hub.
- **Closed by default:** one check stands in front of every route. A route is open only if it says so, and only logging in, logging out and asking whether a login is needed do.
- **Guessing:** one password is checked at a time. After 5 wrong ones in a row the hub looks at none for 1 second, doubling up to 30, for everyone together.
- **Other sites:** the checks of ADR 0030 on `Origin` and `Sec-Fetch-Site` stay and cover logging in and out too. The check that `Host` is loopback applies only without a password.
- **Encryption** is not the hub's job: it speaks plain HTTP, and a tunnel or proxy in front adds HTTPS.
- **One dependency:** `golang.org/x/term`, from the Go team, to read the password unseen. The standard library cannot do that.

## Alternatives considered
- **A login in front of the hub, such as Cloudflare Access:** nothing to build, with single sign-on and second factors. But it protects only those who use that provider, and one wrong setting there would show every log. It can still be put in front as a second lock.
- **HTTP basic auth:** the least to build, and browsers have it built in. But there is no real logging out, the browser sends the password with every request, so each one would need the slow check or a cache of it, and it would not look like the design.
- **Sessions in the store:** a restart would not log anyone out. But it changes the store's format, and an older hub refuses a newer store, so an update could no longer be rolled back.
- **A signed cookie without sessions in the hub:** survives restarts, but logging out could not end it, and the signing key would be one more secret to keep.
- **Waits per visitor's address:** would not let a stranger slow down the owner. But behind a tunnel all visitors share one address, and a header that names the real one can be made up by anyone who reaches the hub directly.
- **Argon2 or bcrypt:** Argon2 makes guessing a stolen hash more expensive, but both need one more module. PBKDF2 is in the standard library, and a long password matters more.

## Consequences
- Easier: the page can be read from anywhere, with any tunnel or proxy. Live tail is behind the same check without further work.
- Harder: every new route is closed until someone decides otherwise. A proxy has to pass on the `Host` header unchanged.
- We live with: a login again after each restart or update. Someone who keeps guessing can keep the owner from logging in for as long as they go on, though not log out a browser that is in. Whoever has the password sees everything. The hub cannot tell whether the way to it is encrypted, so an operator who publishes the plain port sends the password in the clear.

## Revisit when
- A second person needs access, or someone may see only some containers.
- The owner is kept from logging in by someone else's guessing.
- Logging in again after updates becomes a chore.
- The hub has to speak HTTPS itself.
