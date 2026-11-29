# 0001. Go only, static binaries, and cmd/devtool as the repository's tooling

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, What this is; [system.md](../design/system.md)

## Context and problem

onedrive-go is a CLI and sync daemon for Linux and macOS that users install by downloading one file. The repository also needs its own verification, release and DoD tooling, and every extra language in the tree is another toolchain to pin, lint and secure ([system.md](../design/system.md), R-6.10.41, R-6.10.5).

## Decision drivers

- one self-contained binary per platform, no runtime to install
- one toolchain to pin and audit
- repository rules that can read the Go AST and the docs themselves

## Considered options

### Go, static binaries, repository tooling in Go (`cmd/devtool`)

- Good: one language; `CGO_ENABLED=0` binaries run anywhere; devtool type-checks and walks the tree it verifies
- Bad: devtool is a large program the repository must maintain and test
- Failure modes: a devtool bug can block every PR; its own tests and `TestDevtoolLinksNoProductPackage` bound it

### Go product plus shell, Make or Python tooling

- Good: quick to start
- Bad: a second toolchain, rules that cannot see the AST, behavior that differs between Linux and macOS shells
- Failure modes: checks that silently pass when a tool is missing

## Decision

Go only. The product ships as static `linux-amd64` and `darwin-arm64` binaries on GitHub Releases, and the repository's own tooling is `cmd/devtool`, which links no product package.

## Consequences

New tooling is written in Go inside `internal/devtool`; shell scripts under `scripts/` are kept to CI and maintainer-setup glue. A dependency is weighed for maintenance and attack surface before it is added.

## Confirmation

`TestDevtoolLinksNoProductPackage` (R-6.10.5) and the depguard rules in `.golangci.yml`; the release workflow builds with `CGO_ENABLED=0` and smoke-tests the Linux binary (R-6.10.41).

## Retirement proof

A platform the product must support that Go cannot target statically, or tooling a Go program cannot reasonably express, shown by a concrete failing case.

## Reversal plan

Port the affected devtool commands to the new tool one profile at a time, keeping `go run ./cmd/devtool verify` as the entry point until CI no longer calls it. Weeks of work; nothing user-visible changes.
