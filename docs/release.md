# Publishing a Yeet release

`yeet/VERSION` supplies the release version for both the OS and the workstation CLI. Update it and the changelog in `yeet/website/docs`, test the changes, and land the commit on main. Create and push an annotated tag matching the version, prefixed with `v`.

Build these files from that exact commit in a clean checkout. Run OS commands from the repository root and Go development commands under `yeet/`. The existing Go module name is retained for source compatibility.

- On x86-64 Linux, run `nix build .#installer` and copy `result/iso/yeet-os-installer.iso` into the release directory. Generate `SHA256SUMS` there with `sha256sum yeet-os-installer.iso > SHA256SUMS`.
- On the same x86-64 Linux builder, run `tools/build-update /path/to/new-directory` and collect its four OS update files.
- With the Go version from `yeet/go.mod`, run `tools/build-cli /path/to/release-directory`. It builds the Mac and Linux CLI for Intel/AMD and ARM, their checksums, the CLI installer script, and the headless USB pairing helper.

Run `tools/publish-release /path/to/release-directory /path/to/notes.md` from the tagged checkout. It checks the 16 files, uploads them to a draft in `yeetrun/yeet-os`, and compares the GitHub digests before marking the release latest. Pass `--check` to verify the local files alone. AMD64 hosts read the OS manifest from this release. AMD64 and ARM64 workstations use the same release for `yeet upgrade`. The nightly workflow publishes workstation previews to a separate prerelease.

## Website

The first version heading in `yeet/website/docs/changelog.mdx` must match the release tag. The publisher checks this even with `--check`. Once the stable release is public, the publisher uses your GitHub CLI login to start [Sync release docs](https://github.com/yeetrun/yeet-website/actions/workflows/sync-release-docs.yml) on the website's main branch. The workflow copies the tagged manual, including the changelog, and checks [the live changelog](https://yeetrun.com/docs/changelog) after the site builds.

If dispatch fails, the release is already public. A maintainer with Actions write access to the website can retry with `gh workflow run sync-release-docs.yml --repo yeetrun/yeet-website --ref main`. The workflow also checks for drift every two hours. A failed live check after a successful sync means the website build or deployment needs attention.
