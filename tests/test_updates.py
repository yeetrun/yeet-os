import hashlib
import io
import json
import os
import runpy
import shutil
import sys
import tarfile
import tempfile
import unittest
from datetime import date
from pathlib import Path
from subprocess import CalledProcessError, CompletedProcess, run
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "installer"))
import update
from system_build import FACTS, build_system


class UpdateTests(unittest.TestCase):
    def test_vm_rollback_fences_older_database_writers(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            profile = root / "system"
            profile.symlink_to("system-7-link")
            marker = Path("etc/yeet-os/vm-data-dir")
            for n in (2, 7):
                (root / f"system-{n}-link" / marker.parent).mkdir(parents=True)
            (profile / marker).write_text(str(root))
            (root / "db.json").write_text('{"DataVersion":16}')
            with self.assertRaisesRegex(ValueError, "matching Catch"):
                update.check_vm_rollback(profile)
            (root / "system-2-link" / marker).write_text(str(root))
            update.check_vm_rollback(profile)
            (root / "vm-restore.pending").touch()
            with self.assertRaisesRegex(ValueError, "Finish VM recovery"):
                update.check_vm_rollback(profile)

    def test_release_model_only_receives_public_titles_and_manual_additions(self):
        script = Path(update.__file__).resolve().parents[1] / "tools/prepare-release"
        tool = runpy.run_path(str(script))
        evidence = tool["evidence"]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            evidence.__globals__["ROOT"] = root
            env = patch.dict(os.environ, {k: v for k, v in os.environ.items() if not k.startswith("GIT_")},
                             clear=True)
            self.enterContext(env)

            def git(*args):
                return run(["git", "-c", "user.name=Test", "-c", "user.email=test@example.org",
                            "-c", "commit.gpgsign=false", *args], cwd=root, check=True,
                           text=True, capture_output=True).stdout.strip()

            git("init")
            git("commit", "--allow-empty", "-m", "Previous version")
            base = git("rev-parse", "HEAD")
            (root / "tools").mkdir()
            (root / "tools/publish-release").write_text("internal")
            git("add", ".")
            git("commit", "-m", "Website sync")
            sync = git("rev-parse", "HEAD")
            (root / "tests").mkdir()
            (root / "tests/other").write_text("not release tooling")
            git("add", "tests")
            git("commit", "-m", "Other tests")
            unrelated = git("rev-parse", "HEAD")
            (root / "feature.py").write_text("public_change = True\n")
            git("add", ".")
            git("commit", "-m", "Local title")
            head = git("rev-parse", "HEAD")
            (root / "feature.py").write_text("local change")
            comparison = {
                "status": "ahead", "base_commit": {"sha": base},
                "commits": [
                    {"sha": sync, "commit": {"message": "Website sync"}},
                    {"sha": head, "commit": {"message": "Public title\n\nCommit body"}},
                ],
                "files": [
                    {"filename": "feature.py", "patch": "+public_change = True"},
                    {"filename": "yeet/website/docs/changelog.mdx", "patch": "+Old release"},
                ],
            }
            self.enterContext(patch.dict(os.environ, OPENAI_API_KEY="test-key", GH_TOKEN="private"))
            expected = {"commit-1": "Public title"}

            def respond(request, timeout):
                if isinstance(request, str):
                    self.assertEqual(request, f"https://api.github.com/repos/yeetrun/yeet-os/compare/v1.0.0...{head}")
                    result = io.BytesIO(json.dumps(comparison).encode())
                    result.url = request
                    return result
                self.assertEqual(request.full_url, "https://api.openai.com/v1/responses")
                payload = json.loads(request.data)
                self.assertEqual(json.loads(payload["input"]), expected)
                self.assertFalse(payload["store"])
                content = {"type": "output_text", "text": '{"bullets":[]}'}
                return io.BytesIO(json.dumps({"status": "completed", "output": [
                    {"type": "message", "content": [content]},
                ]}).encode())

            with patch("urllib.request.urlopen", side_effect=respond) as calls:
                tool["generate"](evidence("v1.0.0", head))
                comparison["files"].append({"filename": "yeet/website/docs/cli/example.mdx",
                                            "patch": "@@ -1 +1 @@\n-Removed\n+Public manual"})
                expected["manual-2"] = "Public manual"
                tool["generate"](evidence("v1.0.0", head))
                self.assertEqual(calls.call_count, 4)

            # Even if GitHub omits files, a mixed release must never recommend skipping.
            comparison["files"] = []
            with patch.dict(evidence.__globals__, public_github=lambda path: comparison):
                self.assertEqual(evidence("v1.0.0", head), {"commit-1": "Public title"})
                comparison["commits"].pop()
                self.assertEqual(evidence("v1.0.0", sync),
                                 {"previous-version": "v1.0.0", "commit-2": "Website sync"})
                self.assertNotIn("previous-version", evidence("v1.0.0", unrelated))

    def test_release_stops_if_public_github_is_unavailable(self):
        script = Path(update.__file__).resolve().parents[1] / "tools/prepare-release"
        tool = runpy.run_path(str(script))
        with patch("sys.argv", [str(script)]), patch("urllib.request.urlopen", side_effect=OSError("offline")) as get:
            with self.assertRaisesRegex(SystemExit, "Cannot read public release history"):
                tool["main"]()
            get.assert_called_once_with("https://api.github.com/repos/yeetrun/yeet-os/releases/latest", timeout=30)

    def test_gc_preserves_live_staged_and_rollback_generations(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            systems = {}
            for n, release in enumerate(["a", "a", "b", "b", "b", "c", "c", "c", "c"], 1):
                system = root / f"closure-{n}"
                version_dir = system / "etc/yeet-os"
                version_dir.mkdir(parents=True)
                (version_dir / "version").write_text(release)
                link = root / f"system-{n}-link"
                link.symlink_to(system)
                age = 200 if n == 9 else 1
                os.utime(link, (age, age), follow_symlinks=False)
                systems[n] = system
            profile = root / "system"
            profile.symlink_to("system-8-link")
            special = systems[2] / "specialisation/rescue"
            special.parent.mkdir()
            special.symlink_to(root / "rescue")
            (root / "rescue").mkdir()
            active = {special.resolve(), systems[3].resolve()}
            # Keep the selected 8, preceding 7, latest distinct release 5,
            # two live systems and recent generation 9 (after a rollback).
            self.assertEqual(update.expired_generations(profile, active, 100), ["1", "4", "6"])

    def test_skill_show_prints_the_bundled_guide_outside_a_yeet_os_checkout(self):
        script = Path(update.__file__).resolve()
        command = [sys.executable, "-B", script, "skill"]
        with tempfile.TemporaryDirectory() as cwd:
            shown = run([*command, "show"], cwd=cwd, capture_output=True, check=True)
            self.assertEqual(
                shown.stdout, script.with_name("agent-guide.md").read_bytes()
            )
            self.assertIn(b"~/yeet-services", shown.stdout)
            self.assertEqual(shown.stderr, b"")

            invalid = run([*command, "show", "extra"], cwd=cwd, capture_output=True)
            self.assertEqual(invalid.returncode, 2)
            self.assertEqual(invalid.stdout, b"")

    def test_boot_status_compares_with_booted_generation_after_a_switch(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            booted, active = root / "booted", root / "active"
            for system in (booted, active):
                system.mkdir()
                (system / "kernel-params").write_text("quiet")
                (system / "kernel").symlink_to(root / "old-kernel")
            (root / "old-kernel").touch()
            (root / "new-kernel").touch()
            with patch.object(update, "BOOTED", booted):
                self.assertEqual(update.boot_changes(active), [])
                (active / "kernel").unlink()
                (active / "kernel").symlink_to(root / "new-kernel")
                (active / "kernel-params").write_text("debug")
                self.assertEqual(update.boot_changes(active), ["kernel", "kernel parameters"])

    def test_only_changed_shared_nixos_inhibitors_block_live_switch(self):
        with tempfile.TemporaryDirectory() as tmp:
            running, target = Path(tmp) / "old", Path(tmp) / "new"
            running.mkdir()
            target.mkdir()
            (running / "switch-inhibitors").write_text('{"dbus":"broker","gone":1}')
            (target / "switch-inhibitors").write_text('{"dbus":"classic","added":2}')
            with patch.object(update, "RUNNING", running):
                self.assertEqual(update.changed_inhibitors(target), ["dbus"])
                (target / "switch-inhibitors").unlink()
                self.assertEqual(update.changed_inhibitors(target), [])

    def test_latest_manifest_uses_tag_pinned_assets_and_checks_before_import(self):
        data = {
            "format": 1,
            "system": update.PUBLIC_RELEASE_SYSTEM,
            "version": "1.2.3",
            **{
                part: {
                    "path": "/nix/store/" + "0" * 32 + "-" + part,
                    "sha256": "0" * 64,
                }
                for part in update.PARTS
            },
        }
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def download(url, dest):
                if url.endswith(".json"):
                    dest.write_text(json.dumps(data))
                else:
                    dest.write_bytes(b"truncated download")

            with (
                patch.object(update, "SYSTEM", update.PUBLIC_RELEASE_SYSTEM),
                patch.object(update, "fetch", side_effect=download) as fetch,
            ):
                release = update.metadata(None, root)
                fetch.assert_called_once_with(
                    f"{update.RELEASES}/latest/download/yeet-os-{update.SYSTEM}.json",
                    root / "manifest.json",
                )
                with (
                    patch.object(
                        update.subprocess, "run", return_value=CompletedProcess([], 1)
                    ),
                    patch.object(update.subprocess, "Popen") as decoder,
                    self.assertRaisesRegex(ValueError, "Checksum mismatch"),
                ):
                    update.restore_parts(release, None, root)
                decoder.assert_not_called()
                name = update.asset("source", update.SYSTEM)
                self.assertEqual(
                    fetch.call_args.args,
                    (f"{update.RELEASES}/download/v1.2.3/{name}", root / name),
                )

    def test_public_manifest_is_amd64_only(self):
        with (
            patch.object(update, "SYSTEM", "aarch64-linux"),
            patch.object(update, "fetch") as fetch,
            self.assertRaisesRegex(ValueError, "available for AMD64 Linux"),
        ):
            update.metadata(None, Path("unused"))
        fetch.assert_not_called()

    def test_release_notes_preserve_history_and_only_publish_the_new_entry(self):
        tools = Path(update.__file__).resolve().parents[1] / "tools"
        prepare = runpy.run_path(str(tools / "prepare-release"))
        check = runpy.run_path(str(tools / "publish-release"))["check_changelog"]
        old = "---\ntitle: Changelog\n---\n\n## May 1, 2026\n\n### v1.2.2\n\n- Previous release.\n"
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp, "changelog.mdx")
            for day in (1, 2):
                entry = "### v1.2.3\n\n- New feature.\n- Run `yeet upgrade`."
                result = prepare["insert_entry"](old, date(2026, 5, day), entry)
                self.assertEqual(result.count("\n## May "), day)
                self.assertTrue(result.endswith("### v1.2.2\n\n- Previous release.\n"))
                path.write_text(result)
                self.assertEqual(check(path, "v1.2.3"), "- New feature.\n- Run `yeet upgrade`.")

    def test_generated_notes_reject_missing_evidence_and_active_mdx(self):
        tools = Path(update.__file__).resolve().parents[1] / "tools"
        check = runpy.run_path(str(tools / "prepare-release"))["checked_notes"]
        for bullets in ([], [{"source": "unknown", "text": "A claim."}],
                        [{"source": "manual-1", "text": "Run {code()}."}],
                        [{"source": "manual-1", "text": "A fix.\n### v2.0.0"}]):
            with self.assertRaises(SystemExit):
                check({"manual-1": "A fix."}, bullets)

    def test_publisher_rejects_a_stale_or_out_of_order_changelog(self):
        repo = Path(update.__file__).resolve().parents[1]
        check = runpy.run_path(str(repo / "tools/publish-release"))["check_changelog"]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp, "changelog.mdx")
            path.write_text("## Today\n\n### v1.2.3\n\n- Fix\n\n### v1.2.2\n")
            check(path, "v1.2.3")
            for tag in ("v1.2.4", "v1.2.2"):
                with self.assertRaisesRegex(SystemExit, "first release"):
                    check(path, tag)
            path.write_text("## Today\n\n### v1.2.3\n\n### v1.2.2\n\n- Older notes.\n")
            with self.assertRaisesRegex(SystemExit, "Missing changelog"):
                check(path, "v1.2.3")

    def test_website_sync_only_runs_after_successful_publication(self):
        repo = Path(update.__file__).resolve().parents[1]
        publish = runpy.run_path(str(repo / "tools/publish-release"))["publish"]
        with patch("subprocess.run", side_effect=CalledProcessError(1, "gh")) as call:
            with self.assertRaises(CalledProcessError):
                publish("v1.2.3")
            call.assert_called_once()
            self.assertIn("--draft=false", call.call_args.args[0])
        with patch("subprocess.run", side_effect=[CompletedProcess([], 0), CompletedProcess([], 1)]) as call:
            with self.assertRaisesRegex(SystemExit, "already public"):
                publish("v1.2.3")
            dispatch = call.call_args.args[0]
            self.assertIn("yeetrun/yeet-website", dispatch)
            self.assertIn("release=v1.2.3", dispatch)

    def test_release_requires_os_cli_and_matching_standalone_packages(self):
        repo = Path(update.__file__).resolve().parents[1]
        release_files = runpy.run_path(str(repo / "tools/publish-release"))["release_files"]
        version = "1.2.3"
        system = "x86_64-linux"
        manifest = {"format": 1, "system": system, "version": version}
        with tempfile.TemporaryDirectory() as tmp:
            assets = Path(tmp)

            def write(name):
                (assets / name).write_bytes(name.encode())
                return hashlib.sha256(name.encode()).hexdigest()

            def write_checked(name, checksum):
                (assets / checksum).write_text(f"{write(name)}  {name}\n")

            write_checked("yeet-os-installer.iso", "SHA256SUMS")
            for name, source in {"install.sh": "yeet/install.sh", "headless-usb": "tools/headless-usb"}.items():
                (assets / name).write_bytes((repo / source).read_bytes())
            for platform in ("darwin", "linux"):
                for arch in ("amd64", "arm64"):
                    name = f"yeet-{platform}-{arch}.tar.gz"
                    write_checked(name, f"{name}.sha256")
            def standalone(arch, machine):
                name = f"catch-linux-{arch}.tar.gz"
                header = b"\x7fELF\x02\x01" + bytes(12) + machine.to_bytes(2, "little")
                with tarfile.open(assets / name, "w:gz") as bundle:
                    for path, value in [("VERSION", b"v1.2.3"), ("catch", header), ("yeet-dashboard", header)]:
                        entry = tarfile.TarInfo(path)
                        entry.size = len(value)
                        entry.mode = 0o755
                        bundle.addfile(entry, io.BytesIO(value))
                sha = hashlib.sha256((assets / name).read_bytes()).hexdigest()
                (assets / f"{name}.sha256").write_text(f"{sha}  {name}\n")

            standalone("amd64", 62)
            standalone("arm64", 183)
            for part in update.PARTS:
                manifest[part] = {
                    "path": f"/nix/store/{'0' * 32}-{part}",
                    "sha256": write(update.asset(part, system)),
                }
            (assets / f"yeet-os-{system}.json").write_text(json.dumps(manifest))
            self.assertEqual(release_files(assets, version).keys(), {p.name for p in assets.iterdir()})
            standalone("arm64", 62)
            with self.assertRaisesRegex(ValueError, "arm64 executable"):
                release_files(assets, version)
            standalone("arm64", 183)
            (assets / "yeet-linux-arm64.tar.gz").unlink()
            with self.assertRaises(FileNotFoundError):
                release_files(assets, version)

    def test_legacy_facts_and_local_imports_survive_without_copying_the_old_tree(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            old = root / "nixos"
            local = old / "local"
            local.mkdir(parents=True)
            (local / "default.nix").write_text("{ imports = [ ./extra.nix ]; }")
            (local / "extra.nix").write_text('{ networking.hostName = "workshop"; }')
            (old / "flake.nix").write_text('base = os.lib.installed machine "bios";')
            (old / "machine.json").write_text("null")
            (old / "host.json").write_text('{"hostname":"home","interfaces":[]}')
            (old / "layout.json").write_text("null")
            (old / "private.key").write_text("exclude")
            with (
                patch.object(update, "SITE", old),
                patch.object(update, "RUNNING", root),
            ):
                site = update.machine_site(root)
            self.assertEqual(json.loads((site / "firmware.json").read_text()), "bios")

            def inspect(*argv):
                flake = next(arg for arg in argv if "#nixosConfigurations" in arg)
                staged = Path(flake.split("#")[0].removeprefix("path:"))
                self.assertEqual(
                    {p.name for p in staged.iterdir()},
                    {*FACTS, "flake.nix", "platform.json", "local"},
                )
                self.assertEqual(
                    (staged / "local/extra.nix").read_bytes(),
                    (local / "extra.nix").read_bytes(),
                )
                self.assertNotIn(
                    "os.lib.installed machine", (staged / "flake.nix").read_text()
                )
                return "system"

            self.assertEqual(
                build_system(inspect, "/os", "/pkgs", site, local=local), "system"
            )

    @unittest.skipUnless(shutil.which("nix"), "requires the Nix CLI")
    def test_site_flake_uses_its_lock_and_loads_alongside_the_local_module(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            local, source, nixpkgs = (root / name for name in ("local", "os", "pkgs"))
            dep = local / "dep"
            dep.mkdir(parents=True)
            source.mkdir()
            nixpkgs.mkdir()
            (dep / "flake.nix").write_text('{ outputs = { self }: { value = "locked"; }; }')
            (nixpkgs / "flake.nix").write_text("{ outputs = { self }: {}; }")
            (source / "flake.nix").write_text("""{
              inputs.nixpkgs.url = "path:./pkgs";
              outputs = { self, nixpkgs }: {
                nixosConfigurations.x86_64-linux.extendModules = { modules }: {
                  config.system.build.toplevel = map (
                    module: (if builtins.isPath module then import module else module).value
                  ) modules;
                };
              };
            }""")
            (local / "default.nix").write_text('{ value = "local"; }')
            site_flake = local / "flake.nix"
            site_flake.write_text("""{
              inputs.dep.url = "path:./dep";
              outputs = { self, dep }: { nixosModules.default.value = dep.value; };
            }""")

            def offline(*argv):
                command = list(argv)
                command.insert(1, "--offline")
                # Evaluate module values instead of building a full NixOS system.
                if "build" in command:
                    command[command.index("build")] = "eval"
                    command.remove("--no-link")
                    command.remove("--print-out-paths")
                    command.append("--json")
                return run(command, text=True, capture_output=True, check=True).stdout

            nix = ("nix", "--extra-experimental-features", "nix-command flakes")
            offline(*nix, "flake", "lock", f"path:{local}")
            lock = local / "flake.lock"
            original_lock = lock.read_bytes()
            self.assertEqual(
                json.loads(build_system(offline, source, nixpkgs, None, local=local)),
                ["local", "locked"],
            )
            self.assertEqual(lock.read_bytes(), original_lock)

            (local / "other").mkdir()
            shutil.copyfile(dep / "flake.nix", local / "other/flake.nix")
            site_flake.write_text(site_flake.read_text().replace("path:./dep", "path:./other"))
            with self.assertRaises(CalledProcessError) as failed:
                build_system(offline, source, nixpkgs, None, local=local)
            self.assertIn("--no-update-lock-file", failed.exception.stderr)
            self.assertEqual(lock.read_bytes(), original_lock)
