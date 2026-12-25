# Findings from the GitHub CLI evaluation (seed 1)

Hand-written companion to `cli-seed1.md`. Nothing in the CLI was changed or tuned for this evaluation. Only the root
module of `cli/cli` is analyzed.

## 1. A handler registered with gRPC hides the mock behind it (three targeted misses, no gap)

Breakage 7 replaces the body of the generated mock `CodespaceHostServerMock.RebuildContainerAsync`
(`internal/codespaces/rpc/codespace/codespace_host_service.v1.proto.mock.go`) with a panic. Three tests of
`internal/codespaces/rpc` fail (`TestRebuildContainerFailure`, `...Full`, `...Incremental`); the targeted tier
names none of them, and the plan reports no gap (exit 0, "1 function(s) reach the change through calls, but none of
them is a test").

The tests never call the mock directly. They register it with a gRPC server
(`codespace.RegisterCodespaceHostServer(s, server)`, which calls `s.RegisterService(&CodespaceHost_ServiceDesc, srv)`)
and send an RPC over TCP. gRPC then calls `_CodespaceHost_RebuildContainerAsync_Handler`, which the service descriptor
holds as a function value, and the handler calls the mock through the `CodespaceHostServer` interface. The plan lists
that handler as the only affected function; its one caller is gRPC, outside the module. This is the documented
standing limit "callbacks given to code outside the module are not followed", the same one behind chi's only miss
(`chi-seed1-findings.md`, finding 1): a function handed to a library that calls it back (an `http.HandlerFunc`
there, a gRPC handler here). The broader tier selects `internal/codespaces/rpc` whole and catches all three.

ripple-rta missed the same three tests; ripple-cha selected them.

## 2. What the sample can and cannot say

- 20 of 30 breakages were caught by no test, among them all 7 type breakages, although 3 of them change an encoding
  (`omitempty` dropped twice, a json key renamed). The suite does not check those encodings.
- The scored breakages are small: 7 of the 10 fail one test, and all 32 failing tests come from 10 breakages. The
  targeted tier's 9.4% miss share is breakage 7 alone. With samples this small, one breakage moves a share by
  several points; the counts are more telling than the percentages.
- The plan is selective on this suite of 2047 tests: median 0.4% for the targeted tier, 3.3% with the broader tier;
  ripple selects 3.3% (rta) to 3.6% (cha). A change to a widely used declaration still selects a lot: breakage 12
  (a string in `var Options` of `internal/config`) targets 670 tests, breakage 17 (`omitempty` dropped from a field of
  `refreshLogEntry`, also in `internal/config`) 763; neither failed a test.
- Two breakages (10, 14) change a byte of the generated protobuf descriptor in `jupyter_server_host_service.v1.pb.go`
  (breakage 10: `0x75` becomes 118); the plan targets no test, and no test failed.
- In breakage 7 a test panicked and stopped its package; 5 tests were rerun alone, none stayed unobserved.
- No failing test is out of reach of its change: for every breakage, the package of every failing test depends (with
  its tests, `go list -deps -test`) on the package that was edited.
- The baseline excluded 7 tests: 4 skipped in every run (Windows-only, environment-dependent) and 3 in
  `pkg/cmd/codespace` that fail in the container because `ssh` needs a passwd entry for the container's user.
