import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SKILLS = Path(__file__).resolve().parents[1] / "nix" / "agent-skill"


@unittest.skipUnless(sys.platform.startswith("linux"), "seeder uses GNU ln")
class AgentSkillTests(unittest.TestCase):
    def seed(self, home):
        subprocess.run(["bash", SKILLS / "seed.sh", home, SKILLS], check=True)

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
                    self.assertIn("yeet skill show", content)
                    if skill == "yeet-os":
                        self.assertIn("~/yeet-services", content)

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
