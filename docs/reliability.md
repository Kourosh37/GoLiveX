# Performance and recovery checks

The deployment scheduler queues ready projects and hosts, with concurrency bounded by the selected worker limits. A failed provider blocks dependent work. Independent jobs continue. Cancellation stops new work. Check remote state after interruptions because already running operations can finish independently.

Image upload batches reuse a compressed chunk buffer. Every chunk is checked before transmission. Resume validates cached lengths, hashes, duplicate metadata and manifest totals. The server verifies the reassembled archive. The chunk format and version 1 workspace schema remain unchanged.

## Reproduce the load tests

```sh
go test -race ./cmd/glx -run 'TestBoundedDeploymentLoad|TestInterruptedChunkStream'
go test ./cmd/glx -run '^$' -bench 'BenchmarkDeploymentQueue|BenchmarkChunkBatch' -benchmem
```

The scheduler fixture uses 4,096 jobs in 32 dependency chains with eight concurrent slots. The tests cover provider failure, independent progress and cancellation. The batch benchmark reads eight 4 MiB chunks from a local cache without Docker or SSH. Compare results on the same machine. These figures measure scheduling and cache processing only.

## Recovery checklist

1. Stop other deployments. Check `glx recovery status PROJECT` and `glx releases PROJECT` on each affected server.
2. Resolve a pending release using the [release recovery guide](releases.md). Inspect migration state and backups before applying any rollback.
3. For an interrupted upload, retry `glx deploy PROJECT --resume --dry-run` then `glx deploy PROJECT --resume`. Keep the same immutable images. Avoid cache cleanup during transfer.
4. Verify `glx service status PROJECT`, application routes, persistent data and the active release. Check [monitoring](monitoring.md) for stale samples and alerts.
5. For host access interruptions follow the separate [console recovery procedure](security.md). Use [project recovery](project-backups.md) for data restoration.
