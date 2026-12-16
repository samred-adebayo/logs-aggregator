# 0036. Enrol agents with a one-time join token and pin the hub's own certificate

- Status: accepted
- Date: 2026-12-16

## Context
The link between agent and hub (ADR 0007) is plaintext, so both programs refuse any address that is not loopback. Logs can hold secrets, and ADR 0017 says nothing goes live before the link is secured. docs/PLAN.md left open whether that means TLS plus a token or mutual TLS.

The operator may have no domain and no certificate authority, and should not have to copy certificates between machines. Nothing may assume a particular provider. ADR 0018 also asked to look again at where a line's host name comes from once agents have an identity, because until now the host was whatever the agent said.

## Decision
The hub makes its own certificate, and an agent joins with a one-time token that carries that certificate's fingerprint. The agent swaps the token for its own long-lived key.

- **Switching it on:** `hub -tls-file <path>` and `agent -key-file <path>`. With them, any address is accepted. Without them, the link stays plaintext and loopback-only.
- **Certificate:** on first start the hub writes a self-signed certificate and its key to the one file at `-tls-file`, mode 0600, and reuses it afterwards. It never replaces a file it cannot read.
- **Pinning:** the agent accepts exactly the certificate whose SHA-256 fingerprint it holds. The TLS handshake still proves that the hub has the matching private key. Names, dates and authorities are not checked, because the fingerprint already names one certificate. TLS 1.3 is the minimum.
- **Join token:** `hub token` prints `lagg1.<secret>.<fingerprint>`. The secret is 256 random bits. It works once, for one hour. The agent reads it from a file or from `LOGS_AGGREGATOR_TOKEN`, never from a command-line value.
- **Agent key:** 256 random bits, sent with each connection inside TLS. The hub finds the agent by the SHA-256 hash of the key. No agent name is sent, so a wrong key and an unknown agent are the same case.
- **What the hub stores:** hashes of secrets and keys, in the store of ADR 0008, so that using a token and adding the agent are one transaction.
- **Host name:** it now comes from the credential. The agent gives its host name once, when it enrols. The hub records it and sets it on every line from that agent, whatever the line says. One host has at most one active agent. The `host` field stays on the line, as ADR 0018 decided.
- **Revoking:** `hub revoke <host>` refuses that agent's next connection. The host can then be enrolled again and continues its history.

## Alternatives considered
- **One shared token for every agent:** the least to build, but one leak exposes every agent, one agent cannot be shut out without changing them all, and the hub cannot tell which agent is talking. It also leaves open how the agent knows it is talking to the right hub.
- **Mutual TLS:** agents prove themselves with certificates and no key is ever sent. But the hub would have to act as a certificate authority, with signing, expiry and revocation lists, and the first certificate would still need a token or a manual copy.
- **A certificate from a public authority:** nothing to pin, but it needs a domain and renewal, which not every operator has.
- **Trust the certificate seen first:** no fingerprint to carry, but whoever answers the first connection is trusted, and would be given the token.
- **The host name as each line gives it:** no change, but any enrolled agent could write lines under another host's name.
- **A separate file for tokens and agents:** keeps old store files unchanged, but adds a second database to mount and back up.

## Consequences
- Easier: no domain, authority or copied certificates. One agent can be shut out alone. Stored lines can be trusted to come from the host they name. The agent may dial the hub by name on a private Docker network, as ADR 0017 foresaw. No new dependency.
- Harder: each new agent needs a token made on the hub's machine. Both files must be on mounted volumes. The store's schema moves to version 2, which older hubs refuse to open.
- We live with: losing the hub's TLS file means enrolling every agent again. Whoever copies an agent's key file can act as that agent until it is revoked. Whoever copies the hub's TLS file can pose as the hub. An open connection survives a revoke until it ends. Renaming a host means revoking and enrolling again. Nothing rotates by itself.

## Revisit when
- There are more agents than one person is willing to enrol by hand.
- A key or the hub's TLS file leaks, or someone needs them replaced on a schedule.
- Agents need different rights, or one host needs two agents.
- The hub has to sit behind a proxy that ends TLS itself, so the agent no longer sees the hub's own certificate.
