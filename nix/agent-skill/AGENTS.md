# Yeet OS host

This server runs Yeet OS, a NixOS system that uses Catch to manage workloads.
Use `hostname` and `yeet-os status` to confirm the host and running release.
Read `AGENTS.local.md` in the current Codex home (`$CODEX_HOME`, normally
`~/.codex`) if present for the operator's site-specific guidance.

- For host configuration, upgrades, networking, storage, or system services,
  use the `yeet-os` skill or run `yeet-os skill show`.
- For containers, services, and VMs managed by Catch, use the `yeet` skill or
  run `yeet skill show`. Use `yeet --host=localhost status` to inspect the
  workloads on this server.
- For local deployments, work as `yeet` in that account's `~/yeet-services`
  workspace. Read the workspace's README and `yeet.toml` before deploying.
