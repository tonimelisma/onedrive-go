# Decisions

One ADR per decision that shapes the code, in MADR 4 form (template: [0000-template.md](0000-template.md)). A superseded ADR stays, its status naming the one that replaced it.

- [0001. Go only, static binaries, and cmd/devtool as the repository's tooling](0001-go-static-binaries-and-devtool.md)
- [0002. Never lose user data: unresolved disagreements become kept conflict copies](0002-never-lose-user-data.md)
- [0003. Files that matter are written atomically](0003-atomic-file-writes.md)
- [0004. File identity is content, not timestamps](0004-content-hash-file-identity.md)
- [0005. The baseline keeps a hash for each side](0005-per-side-hash-baselines.md)
- [0006. The state database is a cache of decisions, not the source of truth](0006-state-db-is-a-cache.md)
- [0007. One SQLite state database per mount](0007-one-database-per-mount.md)
- [0008. No compatibility requirement before the first users](0008-no-compatibility-shims.md)
- [0009. Every merge to main is released by one attested workflow](0009-every-merge-is-released.md)
- [0010. Functional core, imperative shell](0010-functional-core-imperative-shell.md)
- [0011. SQLite owns the structural diff; Go decides](0011-sqlite-diff-go-decides.md)
- [0012. The planner compares paths; an identity-keyed planner was rejected](0012-path-keyed-planner.md)
- [0013. Watch mode is the primary runtime](0013-watch-primary-runtime.md)
- [0014. The multi-mount control plane is separate from the single-mount runtime](0014-control-plane-separate-from-runtime.md)
- [0015. internal/sync is split along authority boundaries](0015-sync-split-by-authority.md)
- [0016. Errors are translated once, at the boundary that understands them](0016-boundary-owned-error-translation.md)
- [0017. Config is flat TOML, edited as text, strict about keys](0017-config-flat-toml-text-edits.md)
- [0018. driveid is a leaf; drive and token resolution belong to config](0018-driveid-leaf-and-config-owned-resolution.md)
- [0019. Transfers use connection deadlines and stall detection, not a total timeout](0019-transfer-stall-deadlines.md)
- [0020. Live tests run only in CI, with test accounts kept in Key Vault](0020-live-tests-in-ci-only.md)
