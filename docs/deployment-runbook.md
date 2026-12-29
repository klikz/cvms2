# CVMS staged deployment runbook

This runbook covers staged deployment. A user-mode/user-systemd staged instance has been verified; system-wide deployment remains pending administrator authentication.

## 1. Prepare and back up

1. Stop the old client and server services cleanly.
2. Back up the data directories, including `config.yaml`, `cvms.db`, `client.key`, and any custom FFmpeg configuration:
   ```sh
   cp -a /path/to/server-data /path/to/backup/server-data
   cp -a /path/to/client-data /path/to/backup/client-data
   ```
3. If SQLite is running, use its online backup facility instead of copying a live database:
   ```sh
   sqlite3 /path/to/server-data/cvms.db ".backup '/path/to/backup/cvms.db'"
   ```
4. Record the current binary versions and the Git commit being deployed.

## 2. Verify before installation

Run in `client/`, `server/`, and `shared/`:

```sh
go test -count=1 ./...
go test -race ./...
go vet ./...
```

Check the regression and integration tests for reconnects, transcoder failures, snapshot cancellation, malformed Annex-B input, slow viewers, and shutdown.

## 3. Staged installation

1. Install the server binary first and restart only the server service.
2. Confirm the server log shows the expected Web UI, WebRTC, and RTSP listeners.
3. Install the client binary on one client machine and restart only that client.
4. Verify that the client connects, is approved, and starts a test camera stream.
5. Repeat for the remaining clients in small groups.

Do not run a new console binary and a service binary against the same data directory or ports simultaneously.

## 4. Monitoring

Watch the server log and `/api/info` live counters, including:

- streams, viewers, transcodes, and connected clients;
- dropped frames and queued bytes;
- stream restarts, client reconnects, and last reconnect duration;
- transcoder start failures and active FFmpeg processes;
- goroutine count.

On clients, watch tunnel status for streams, transcodes, FFmpeg processes, and goroutines. Check actual video in WebRTC, MSE, and RTSP output, not just listener startup.

## 5. Rollback

1. Stop the newly installed service.
2. Restore the previous binary and, if required, the backed-up configuration/database.
3. Restart the previous service and verify login, client approval, and one live camera per output protocol.
4. Preserve logs from the failed deployment for diagnosis; do not delete them during rollback.

## 6. User systemd deployment

The verified staged instance uses these user unit files:

- `/home/ai-pc/.config/systemd/user/cvms-server.service`
- `/home/ai-pc/.config/systemd/user/cvms-client.service`

Manage them without root privileges:

```sh
systemctl --user daemon-reload
systemctl --user enable --now cvms-server.service
systemctl --user enable --now cvms-client.service
systemctl --user status cvms-server.service cvms-client.service
```

For rollback, stop the client first and then the server, restore the backed-up
configuration/database if needed, and restart the previous binaries. User
services persist for the user manager; system-wide boot services still require
administrator authentication.

## 7. Completion criteria

Deployment is complete only after a staged canary client and server have passed live-video checks, the metrics remain bounded, and rollback has been tested or explicitly accepted as not tested.
