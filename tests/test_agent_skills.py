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

            for home in (root, user):
                self.seed(home)
                self.seed(home)
                for app in (".agents", ".claude"):
                    for skill in ("yeet", "yeet-os"):
                        installed = home / app / "skills" / skill
                        if installed == custom:
                            continue
                        self.assertEqual(installed.readlink(), SKILLS / skill)
                        content = (installed / "SKILL.md").read_text()
                        self.assertIn(f"\nname: {skill}\n", content)
                        self.assertIn("yeet skill show", content)
                        if skill == "yeet-os":
                            self.assertIn("~/yeet-services", content)

            self.assertEqual(custom.readlink(), Path(temp, "custom target"))
            self.assertEqual(manual.read_text(), "User skill\n")
            self.assertEqual(stat.S_IMODE(standard.stat().st_mode), 0o751)
