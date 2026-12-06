# Dashboard Development

## Use the host’s normal dashboard URL

When the user needs real payloads, use the selected Yeet OS host’s existing
tailnet HTTPS dashboard. Get its URL, SSH target, and deployment scope from the
request or the host configuration. Catch serves HTTPS, enforces the existing
grants, and forwards dashboard requests to `/run/yeet-dashboard/http.sock`.
The dashboard reads live inventory from Catch and keeps telemetry history and
chat metadata in its systemd state directory. A local asset server or an isolated
dashboard with a fresh database gives a different view of that data.

1. On the target, check `uname -m` and record the current service configuration
   with `systemctl show yeet-dashboard.service -p User -p ExecStart -p RuntimeDirectory -p StateDirectory -p DropInPaths`.
   Open the HTTPS URL and check that the operator can already see the data
   relevant to the feedback. Check for dashboard work that a restart would
   interrupt.
2. Build from the `yeet/` Go module using the target architecture
   (`x86_64` → `amd64`, `aarch64` → `arm64`). Set `dashboard_arch` and
   `dashboard_build` to the Go architecture and a scratch output path.

   ```sh
   env CGO_ENABLED=0 GOOS=linux GOARCH="$dashboard_arch" \
     mise exec -- go build -trimpath -o "$dashboard_build" ./cmd/yeet-dashboard
   ```

   The plain Go build embeds the frontend but omits the generated Yeet Connect
   installer archive. Preserve `/dashboard/yeet-connect-macos.tar.gz` when the
   installed host serves it. Before switching, save the archive from the existing
   HTTPS endpoint and add it via `go build -overlay`. In the overlay JSON, map
   the absolute path to `cmd/yeet-dashboard/web/yeet-connect-macos.tar.gz` to
   the saved archive's absolute path under `Replace`. If the archive itself is
   changing, build it with the packaging steps in [package.nix](../../package.nix).
3. Upload the binary to a private deployment directory on the target and move
   it into place after the transfer completes. If you run an isolated smoke
   test first, give it its own runtime and state directories and check its
   Unix socket over SSH. Use a uniquely named drop-in in
   `/run/systemd/system/yeet-dashboard.service.d/`. In the example below,
   replace `/absolute/path/to/development/yeet-dashboard` with the staged
   binary, executable by the dashboard service user.

   ```ini
   [Service]
   ExecStart=
   ExecStart=/absolute/path/to/development/yeet-dashboard
   ```

   Run `sudo systemctl daemon-reload` and
   `sudo systemctl restart yeet-dashboard.service`. Keep Catch, the original
   dashboard socket and state directory, and the existing service environment
   in place. Restore the packaged service if the development service fails to
   start or the HTTPS checks fail.
4. Verify from the operator-facing HTTPS URL. With `dashboard_url` set to that
   URL without the trailing slash, check for populated responses.

   ```sh
   curl -fsS "$dashboard_url/dashboard/inventory" |
     jq -e 'select(.at > 0) | {hostname, services: (.services | length)}'
   curl -fsS "$dashboard_url/dashboard/sample" |
     jq -e 'select(.at > 0) | {at, samples: (.values | length)}'
   curl -fsS "$dashboard_url/dashboard/history?range=1h" |
     jq -e '{points: (.points | length)}'
   ```

   Compare with the baseline and verify the affected view in the browser using
   an actual service, chart, log, or chat available to the operator. Initial
   inventory may take a few seconds after a restart. If the page is blank,
   check the browser console, network responses, and
   `journalctl -u yeet-dashboard.service`.
5. To roll back, remove only the drop-in created for this session, reload
   systemd, restart `yeet-dashboard.service`, and verify the HTTPS URL again.
   The drop-in under `/run` also expires at reboot. Stop any local asset watcher
   and isolated test service when the session ends.

## Make frontend saves visible immediately

The frontend lives in `web/` and is embedded by default. For a feedback
session, use a temporary Go overlay to make the static handlers in `main.go`
serve a synced host directory. Keep the existing API routes, content types, and
Content Security Policy. Mark the page **Development**. Watch the frontend
directory and sync changes on save, for example with `rsync --delay-updates`.
Publish a new revision only after the sync succeeds. Have the development
JavaScript poll the revision through an existing static route such as
`/dashboard/mark.svg?dev-revision=1` so it works through Catch's route list.
Reload when the development revision changes. Use `Cache-Control: no-store`
for the development assets and verify that a save reloads the HTTPS page.

Rebuild and restart only the dashboard service for Go dashboard changes.
Catch-side routes and authorization live in
[`pkg/catch/dashboard.go`](../../pkg/catch/dashboard.go) and require a separate
Catch build when they change. Keep temporary build, sync, and host configuration
out of the product diff that goes into the OS update.
