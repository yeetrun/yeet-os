import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SKILLS = Path(__file__).resolve().parents[1] / "nix" / "agent-skill"
HOST_INSTRUCTIONS = SKILLS / "AGENTS.md"
LOCAL_TEMPLATE = SKILLS / "AGENTS.local.md"


@unittest.skipUnless(sys.platform.startswith("linux"), "seeder uses GNU ln")
class AgentSkillTests(unittest.TestCase):
    def seed(self, home, instructions=HOST_INSTRUCTIONS):
        subprocess.run(
            ["bash", SKILLS / "seed.sh", home, SKILLS, instructions, LOCAL_TEMPLATE],
            check=True,
        )

    def test_seeds_both_skills_and_preserves_user_files(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp, "root")
            user = Path(temp, "yeet user")
            standard = user / ".agents/skills"
            standard.mkdir(parents=True)
            standard.chmod(0o751)
            manual = standard / "manual/SKILL.md"
            manual.parent.mkdir()
            manual.write_text("User skill\n")
            custom = user / ".claude/skills/yeet"
            custom.parent.mkdir(parents=True)
            custom.symlink_to(Path(temp, "custom target"))
            legacy = root / ".claude/skills/yeet"
            legacy.parent.mkdir(parents=True)
            legacy.symlink_to(SKILLS / "yeet")

            for home in (root, user):
                self.seed(home)
                self.seed(home)
                for skill in ("yeet", "yeet-os"):
                    installed = home / ".agents/skills" / skill
                    self.assertEqual(installed.readlink(), SKILLS / skill)
                    content = (installed / "SKILL.md").read_text()
                    self.assertIn(f"\nname: {skill}\n", content)
                    self.assertIn(f"{skill} skill show", content)

            self.assertEqual(custom.readlink(), Path(temp, "custom target"))
            self.assertFalse(legacy.is_symlink())
            self.assertFalse((root / ".claude/skills/yeet-os").is_symlink())
            self.assertFalse((user / ".claude/skills/yeet-os").is_symlink())
            self.assertEqual(manual.read_text(), "User skill\n")
            self.assertEqual(stat.S_IMODE(standard.stat().st_mode), 0o751)

    def test_preserves_skills_when_legacy_directory_is_a_user_alias(self):
        with tempfile.TemporaryDirectory() as temp:
            home = Path(temp)
            self.seed(home)
            self.assertFalse((home / ".claude").exists())
            legacy = home / ".claude/skills"
            legacy.parent.mkdir()
            legacy.symlink_to(home / ".agents/skills")
            self.seed(home)
            self.assertEqual((legacy / "yeet").readlink(), SKILLS / "yeet")
            self.assertEqual((legacy / "yeet-os").readlink(), SKILLS / "yeet-os")

    def test_managed_instructions_follow_the_os_and_local_template_is_seeded_once(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            home = root / "user"
            instructions = root / "AGENTS.md"
            instructions.write_text("First release\n")
            self.seed(home, instructions)

            managed = home / ".codex/AGENTS.md"
            local = home / ".codex/AGENTS.local.md"
            self.assertEqual(managed.readlink(), instructions)
            self.assertEqual(managed.read_text(), "First release\n")
            self.assertEqual(local.read_bytes(), LOCAL_TEMPLATE.read_bytes())
            self.assertFalse(local.is_symlink())
            self.assertEqual(stat.S_IMODE(local.stat().st_mode), 0o600)
            self.assertFalse((home / "AGENTS.md").exists())
            self.assertFalse((home / "AGENTS.local.md").exists())

            instructions.write_text("Second release\n")
            local.write_text("Operator notes\n")
            self.seed(home, instructions)
            self.assertEqual(managed.read_text(), "Second release\n")
            self.assertEqual(local.read_text(), "Operator notes\n")

            local.unlink()
            self.seed(home, instructions)
            self.assertFalse(local.exists())

    def test_preserves_existing_home_workspace_and_codex_instructions(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            managed = home / "AGENTS.md"
            managed.symlink_to(home / "missing-user-file")
            local = home / "AGENTS.local.md"
            workspace = home / "yeet-services/AGENTS.md"
            codex_local = home / ".codex/AGENTS.local.md"
            existing = (
                local, workspace, codex_local, home / ".codex/AGENTS.md",
                home / ".codex/AGENTS.override.md",
            )
            for path in existing:
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(f"Operator's {path.relative_to(home)}\n")

            self.seed(home)

            self.assertEqual(managed.readlink(), home / "missing-user-file")
            for path in existing:
                self.assertEqual(path.read_text(), f"Operator's {path.relative_to(home)}\n")

            codex_local.unlink()
            self.seed(home)
            self.assertFalse(codex_local.exists())

    def test_existing_seed_marker_preserves_the_choice_to_delete_the_template(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            marker = home / ".local/state/yeet-os/agent-instructions-initialized"
            marker.parent.mkdir(parents=True)
            marker.touch()

            self.seed(home)

            self.assertEqual((home / ".codex/AGENTS.md").readlink(), HOST_INSTRUCTIONS)
            self.assertFalse((home / ".codex/AGENTS.local.md").exists())
