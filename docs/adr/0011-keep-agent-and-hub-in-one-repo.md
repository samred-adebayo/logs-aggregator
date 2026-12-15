# 0011. Keep the agent and the hub in one repo, sharing the gRPC contract

- Status: accepted
- Date: 2026-12-07

## Context
The project has two programs: an agent that runs on the VPS and follows container logs, and a hub that receives, stores and serves them. They talk over the gRPC contract in ADR 0007, whose `.proto` file and generated Go code live in `proto/logsv1`. docs/PLAN.md listed "Repos: agent and hub in one repo (sharing the `.proto` contract) or two?" as an open decision for Phase 3. Issue #7 then built Phase 3 in this repo: `cmd/hub` sits next to `cmd/agent`, both import `proto/logsv1` from the one Go module `github.com/samred-adebayo/logs-aggregator`, and one test runs an agent and a hub in a single process. The code already relies on this layout, so the reasons for it are written down here before later phases (storage, UI, several agents) build further on it.

## Decision
The agent and the hub live in one repository and one Go module. The agent is `cmd/agent`, the hub is `cmd/hub`, shared code is under `internal/`, and the wire contract is `proto/logsv1` (`logs.proto` plus its committed generated code), imported by both programs. A change to the contract lands in one pull request together with both ends that use it.

## Alternatives considered
- **Two repos, one for the agent and one for the hub:** each repo would need its own copy of the `.proto`, or a third repo or published module for the contract. Then every contract change becomes several pull requests and a version bump, done in the right order. The agent and the hub could no longer be tested end to end in one `go test` run. With one owner and one release cadence, these costs buy nothing.
- **One repo with several Go modules (agent, hub, contract), joined by a `go.work` file:** this would let the agent and the hub carry different dependency sets and be versioned apart. In exchange it brings per-module tags, `replace` directives and a workspace file that every tool and CI has to respect. Nothing needs separate versions yet.

## Consequences
- Easier: one pull request changes the contract and both ends together. Agent-to-hub tests run in one process and one CI job. There is one `go.mod` to keep updated, and `internal/` packages can be shared without being made public.
- Harder: the agent and the hub share one dependency list in `go.mod`, so updating a module the hub needs also touches the agent's build (each binary still links only what it imports). They are tagged and released together.
- We live with: `proto/logsv1` can be imported by other programs as `github.com/samred-adebayo/logs-aggregator/proto/logsv1`, so it is a public contract and follows ADR 0007's rules on field numbers. Once there are several VPSs, an agent and a hub built from different commits will talk to each other, so sharing one repo does not remove the need for wire compatibility.

## Revisit when
- Someone outside this repo asks to import the contract, or to build their own agent or client, without pulling in the whole module.
- An agent release has to wait on unrelated hub work, or the reverse, twice.
- The agent binary grows by more than a few megabytes because of a dependency that only the hub needs.
