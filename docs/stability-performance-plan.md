# CVMS stability and performance implementation plan

Status: **in progress**
Goal: fix the correctness and lifecycle issues found in the client/server audit, then apply the planned performance improvements.

## 1. Baseline and regression tests

- [x] Create a dedicated fix branch and record the clean baseline.
- [x] Run the existing client, server and shared test suites.
- [x] Add regression tests before each fix for reconnects, transcoder failures, stale stream errors, partial parameter sets, malformed Annex-B input, snapshot cancellation and queue overflow.
- [ ] Keep changes in small, reviewable commits.

## 2. Shared media and protocol foundation

- [x] Fix `shared/media/annexb.go` `ParamCache.Fix` to detect VPS, SPS and PPS independently and add only missing parameter sets in canonical order.
- [x] Avoid recopying unchanged parameter sets in `ParamCache.Update` while retaining ownership copies.
- [x] Add NAL/AU size limits to `AUReader`, resynchronize or return an error on overflow, and prevent unbounded buffer growth.
- [x] Preserve data returned together with a non-EOF read error; drain buffered NALs before returning the error and flush the current AU only on EOF.
- [x] Include H.264 data-partition-A NAL type 2 in AU-boundary detection without treating partition B/C as independent picture starts.
- [x] Reduce retention of the reader backing arrays by returned AUs, using owned buffers or generation-based buffers without overwriting queued frames.
- [x] Define a maximum binary payload size in `shared/protocol/protocol.go` and enforce a matching WebSocket read limit in the client.
- [x] Add focused tests in `shared/media/annexb_test.go` and new protocol tests.

## 3. Server stream lifecycle

- [x] On client reconnect, stop runs belonging to the old connection before installing the replacement and start fresh runs for the new connection.
- [x] Reject video and control messages unless the connection is still current.
- [x] Make `onStreamError` revalidate both the looked-up run and connection identity before changing state or stopping a stream.
- [x] Retry a transcoder after `cmd.Start` failure using `tcRetryAt`, or make the watchdog retry needed nil/starting transcoders.
- [x] Make the transcoder input queue byte-bounded; on overflow stop mid-GOP delivery, reset keyframe requirements, and avoid serializing an AU that will be dropped.
- [x] Cancel pending snapshot calls when their client disconnects and clean up their hub state.
- [x] Bound MSE initialization and frame stalls, and reject or safely handle subscriptions to offline clients.
- [x] Do not recycle H.264 WebRTC sample buffers while the Pion payloader can still reference their SPS/PPS slices.
- [x] Add split parameter-set regression tests for the WebRTC payloader ownership fix.
- [x] Add explicit hub/API shutdown for viewers, event connections, idle timers, transcoders, audit writer and other streaming goroutines before closing the database.
- [x] Make RTSP mount lookup/hold atomic and make close/open operations generation-safe.

## 4. Client stability

- [x] Derive snapshot HTTP, decode and grab timeouts from the caller context instead of `context.Background()`.
- [x] Make snapshot semaphore acquisition context-aware.
- [x] Coordinate shared snapshot operations with cancellation/reference counting.
- [x] Detect HTTP snapshot responses larger than 16 MiB instead of caching truncated JPEG data.
- [x] Associate cached keyframes with stream ID/generation and clear only the matching entry.
- [x] Remove all per-camera state on camera deletion and prevent in-flight snapshot completion from resurrecting deleted camera state.
- [x] Stop the tunnel status sender when the tunnel context ends, or add an explicit close/wait mechanism.
- [x] Make `client/internal/config.Store.Update` atomic by applying callbacks to a deep copy and swapping the in-memory config only after a successful save; preserve `errUnchanged` behavior.
- [x] Cache normalized unsupported-codec probe results so unsupported sources are not probed on every stream start.

## 5. FFmpeg and GPU pipelines

- [x] Initialize an explicitly requested CPU encoder synchronously and avoid unnecessary clip generation when there are no GPU candidates.
- [x] Retry failed GPU test-clip generation instead of caching failure forever, and never substitute a raw color source for a required GPU verification.
- [x] Tie background probes to application shutdown, track them, and remove temporary clip files after use or shutdown.
- [x] Replace unbounded `CombinedOutput` probe capture with bounded diagnostic output.
- [x] Resolve numeric Linux VAAPI/QSV device indexes to DRM render-node paths, or require and validate render-node paths.
- [x] Honor `keepOnGPU` for QSV and D3D11VA with compatible hardware output formats and filter/upload paths.
- [x] Make virtual-sub scaling consistent across CPU, CUDA, VAAPI, QSV and D3D11VA, using exact dimensions or aspect-preserving scale+pad and aligning advertised metadata.

## 6. Performance improvements

- [x] Move camera synchronization/status database work off the media read loop using a bounded control worker.
- [x] Batch camera database operations to reduce SQLite contention further.
- [x] Reduce MSE AVCC/fMP4 double serialization with reusable output buffers or direct final-fragment marshaling.
- [x] Add dropped-frame, queue-byte, stream-restart, transcoder-failure and reconnect counters.
- [x] Add reconnect-duration, goroutine and process-count metrics.
- [x] Benchmark the changed hot paths before claiming performance improvements.

## 7. Verification and rollout

- [x] Run `go test -count=1 ./...` in client, server and shared modules.
- [x] Run race-enabled tests for hub, rtspout, cameras, tunnel, media and ffmpegx.
- [x] Run `go vet ./...` in all three modules.
- [x] Add real WebSocket reconnect and control-worker integration coverage.
- [x] Complete the fake RTSP/FFmpeg matrix for H.264/H.265, malformed input, start failure and cancellation; WebSocket reconnect and shutdown are covered by integration/lifecycle tests.
- [x] Run a hub load smoke test (20 unique streams, 40 viewers) with queue, drop and memory observations.
- [x] Run full network and transcoder load tests (6 WebSocket clients/6 streams/12 viewers plus 8 transcoder streams/16 viewers).
- [x] Validate CPU H.264/H.265 synthetic pipelines.
- [x] Validate live MSE/fMP4 and RTSP H.264/H.265 output with real local peers.
- [x] Validate live WebRTC output with a real Pion peer and RTP packet delivery.
- [ ] Validate CUDA, VAAPI, QSV and D3D11VA where hardware is available (CUDA remains blocked by GPU memory; VAAPI returned a driver error).
- [x] Prepare a staged deployment runbook with backup, monitoring and rollback instructions.
- [x] Perform an isolated local staged canary with alternate ports and temporary data directories.
- [x] Perform an isolated user-mode staged deployment from the default builds directories (autostart disabled; HTTP and client connection verified).
- [x] Verify staged deployment clean shutdown, configuration/database backup and restart persistence.
- [x] Install and verify persistent user systemd services for the staged deployment.
- [ ] Install system-wide services (requires administrator authentication).
- [x] Create small, reviewable commits.

## Progress log

- Plan saved on `fix/stability-performance`; clean baseline and all existing module tests passed. Implementation started.
- Shared media/protocol phase completed: parameter sets, bounded AUReader, read-error handling, H.264 type-2 boundaries, owned NAL buffers and message limits implemented. Media/protocol tests and race tests pass.
- Server lifecycle phase implemented: reconnect ownership, stale-error validation, transcoder retry/byte queue, snapshot cancellation, MSE timeouts/offline checks, WebRTC buffer ownership, RTSP mount atomicity and explicit shutdown. Hub/RTSP/API tests and race tests pass.
- Client stability phase implemented: cancellable snapshots, oversized HTTP snapshot rejection, generation-based camera cleanup, keyframe stream references, atomic config updates, tunnel shutdown and unsupported-codec probe caching. Client tests and race tests pass.
- FFmpeg/GPU phase implemented: synchronous CPU encoder selection, retryable test clips, cancellable/tracked probes, bounded diagnostics, temporary-file cleanup, VAAPI device resolution, keep-on-GPU arguments and consistent scaling. FFmpeg tests pass; real GPU validation remains pending.
- Performance phase implemented: bounded control worker off the media read loop, reusable MSE AVCC buffers, streaming counters and hot-path benchmarks. Benchmark results: MSE AVCC ~1.8 µs/op with 1 allocation; Annex-B reader ~57 µs/op for the 100-frame test stream. These are local measurements, not a production load-test claim.
- Final verification: full `go test -count=1 ./...`, full `go test -race ./...` and `go vet ./...` passed in client, server and shared modules; localization JSON validation and `git diff --check` also passed.
- Additional implementation round completed: shared snapshot reference counting, WebRTC split-parameter regression test, DB `RETURNING` upserts and batched camera status updates, reconnect/goroutine/process metrics, real WebSocket reconnect integration and a 20-stream/40-viewer load smoke test.
- Hardware validation: CPU H.264 and H.265 synthetic pipelines passed. CUDA failed because the GPU was nearly full (22986 MiB used by another process out of 24564 MiB); VAAPI failed with a driver error. QSV/D3D11VA and live-camera validation remain unavailable or unverified.
- Deployment runbook saved at `docs/deployment-runbook.md`. An isolated local canary passed HTTP checks and clean SIGTERM shutdown; production deployment has not been performed.
- Second implementation round: fake RTSP H.264/H.265, malformed-input and FFmpeg-start-failure integration tests; real WebSocket network load (6 clients/6 streams/12 viewers) and transcoder load (8 streams/16 viewers) passed with race detection. FFmpeg process accounting now decreases after `cmd.Wait`, and full client/server/shared tests, race tests and vet pass.
- Hardware recheck: CUDA remains blocked by another process using 23952/24564 MiB; VAAPI remains unavailable.
- Third implementation round: live MSE/fMP4 integration passed with a real WebSocket/fMP4 peer and race detection; RTSP H.264/H.265 `TestPlay` and `TestDisconnect` passed with real RTP peers. Full server tests pass.
- Fourth implementation round: live WebRTC offer/answer and RTP packet delivery passed with a real Pion peer and race detection; full server tests pass.
- Fifth implementation round: CUDA still fails with `CUDA_ERROR_OUT_OF_MEMORY`; VAAPI `nvidia`, `iHD` and `i965` driver attempts all fail to initialize. `docs/hardware-validation.md` records the evidence and exact re-test commands.
- Fifth implementation round also started a user-mode staged server/client instance from `server/builds` and `client/builds` with autostart disabled and CPU fallback. Server HTTP 401 (authentication required), client HTTP 200, and client connection were verified; the processes remain running. System service installation was not performed because sudo requires authentication.
- Sixth implementation round: clean SIGTERM shutdown, configuration/database backup and restart persistence passed; replacement server/client processes are running and HTTP checks pass. Full server tests also pass with the staged instance active.
- Seventh implementation round: persistent user systemd units were installed for `cvms-server` and `cvms-client`; both are active and enabled, the client reconnected, and HTTP checks passed. A pre-migration configuration/database backup was also created. System-wide services still require administrator authentication.
- Small commits are used for each implementation round.
- Remaining: system-wide service installation and CUDA/VAAPI/QSV/D3D11VA validation (see `docs/hardware-validation.md`).
