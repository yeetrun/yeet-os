# Publishing a Yeet release

## Prepare the release

Land the changes on main first. From an up-to-date checkout with full history, run `tools/prepare-release` with `OPENAI_API_KEY` set. It bumps `yeet/VERSION` for both the OS and CLI and drafts the website changelog. The default is the next patch. Pass a version such as `1.0.0` for a different bump. Use `--preview` to generate without writing.

The tool reads the latest stable release, main revision and comparison anonymously from public GitHub. Local Git checks the revision and filters commit IDs by path. Only public commit titles and additions to Markdown pages in `yeet/website/docs/` (excluding the changelog) go to OpenAI's GPT-5.4 mini as evidence. The generator excludes commit bodies, source patches and local edits. For changes without manual updates, write descriptive commit titles since those are the only evidence available.

For a release confined to the preparation or publishing tools and their tests or instructions, the generator checks the full file list locally and includes the previous public tag so the model can explain who can skip the update. If public history is unavailable or the model otherwise finds no user-facing changes, preparation stops before writing either file. The website never needs an API key. Publishing still requires a signed-in GitHub CLI.

Review the printed sources and the diff in `yeet/website/docs/changelog.mdx`. Check the claims and any required upgrade steps against the release range, especially for large changes where the excerpts may omit details. Edit the draft in place if needed. Test and land both files on main, then create and push an annotated tag matching the version, prefixed with `v`.

## Build and publish

Build these files from that exact commit in a clean checkout. Run OS commands from the repository root and Go development commands under `yeet/`. The existing Go module name is retained for source compatibility.

- On x86-64 Linux, run `nix build .#installer` and copy `result/iso/yeet-os-installer.iso` into the release directory. Generate `SHA256SUMS` there with `sha256sum yeet-os-installer.iso > SHA256SUMS`.
- On the same x86-64 Linux builder, run `tools/build-update /path/to/new-directory` and collect its four OS update files.
- With the Go version from `yeet/go.mod`, run `tools/build-cli /path/to/release-directory`. It builds the Mac and Linux CLI for Intel/AMD and ARM, their checksums, the CLI installer script, and the headless USB pairing helper. Stable builds also produce `catch-linux-{amd64,arm64}.tar.gz` and checksums. These bundles contain Catch and the dashboard from this checkout. Only these Catch builds select the standalone profile.

Run `tools/publish-release /path/to/release-directory` from the tagged checkout. New GitHub drafts use the tagged changelog bullets. An optional second argument supplies a Markdown file to override the GitHub notes. The publisher checks all 20 files, including both standalone bundle versions and executable architectures, uploads them to a draft in `yeetrun/yeet-os`, and compares the GitHub digests before marking the release latest. Pass `--check` to verify the local files alone. AMD64 hosts read the OS manifest from this release. AMD64 and ARM64 workstations use the same release for `yeet upgrade`. The nightly workflow publishes workstation previews to a separate prerelease.

## Website

The first version heading in `yeet/website/docs/changelog.mdx` must match the release tag. The publisher checks this even with `--check`. Once the stable release is public, the publisher uses your GitHub CLI login to start [Sync release docs](https://github.com/yeetrun/yeet-website/actions/workflows/sync-release-docs.yml) on the website's main branch. The workflow copies the tagged manual, including the changelog, and checks [the live changelog](https://yeetrun.com/docs/changelog) after the site builds.

If dispatch fails, the release is already public. A maintainer with Actions write access to the website can retry with `gh workflow run sync-release-docs.yml --repo yeetrun/yeet-website --ref main`. The workflow also checks for drift every two hours. A failed live check after a successful sync means the website build or deployment needs attention.
