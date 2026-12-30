"""scripts/dev.sh reset 不许删挂着命名卷的数据库容器。用假的 docker，不碰真容器。"""
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

DEV_SH = Path(__file__).with_name("dev.sh")
CONTAINER = "salon-dev-db-59999"
FAKE_DOCKER = """#!/bin/bash
echo "$*" >> "$FAKE_LOG"
case "$1 $2" in
  "ps -a") [ -z "$FAKE_PS_FAIL" ] || exit 1; printf '%s\\n' "$FAKE_NAMES" ;;
  "inspect -f")
    case "$3" in
      *Mounts*) [ -z "$FAKE_INSPECT_FAIL" ] || exit 1; printf '%s\\n' "$FAKE_MOUNTS" ;;
      *) echo true ;;
    esac ;;
  "run -d") exit 9 ;;  # 走到重建就停，不真的启动
  "inspect "*) exit 1 ;;
esac
"""


class ResetGuardTest(unittest.TestCase):
    def reset(self, **fake):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "scripts").mkdir()
            (root / "bin").mkdir()
            shutil.copy(DEV_SH, root / "scripts/dev.sh")
            docker = root / "bin/docker"
            docker.write_text(FAKE_DOCKER)
            docker.chmod(0o755)
            log = root / "docker.log"
            log.touch()
            env = {k: v for k, v in os.environ.items() if not k.startswith("DEV_")}
            env.update(PATH=f"{root / 'bin'}:{env['PATH']}", FAKE_LOG=str(log), FAKE_NAMES=CONTAINER, FAKE_MOUNTS="",
                       FAKE_PS_FAIL="", FAKE_INSPECT_FAIL="", DEV_DB_PORT="59999", DEV_BACKEND_ADDR="127.0.0.1:59998",
                       DEV_ADMIN_PORT="59997", DEV_WAIT_SECONDS="1")
            env.update(fake)
            run = subprocess.run(["bash", str(root / "scripts/dev.sh"), "reset"], env=env, capture_output=True,
                                 text=True, timeout=30)
            return run, log.read_text()

    def assert_untouched(self, run, calls):
        self.assertEqual(run.returncode, 1, run.stderr)
        self.assertNotIn("rm -f", calls)
        self.assertNotIn("stop ", calls)

    def test_named_volume_is_refused_before_anything_stops(self):
        run, calls = self.reset(FAKE_MOUNTS="volume salon-daily-real /var/lib/docker/volumes/salon-daily-real/_data")
        self.assert_untouched(run, calls)
        self.assertIn("reset 已拒绝", run.stderr)
        self.assertIn("salon-daily-real", run.stderr)

    def test_bind_mount_is_refused(self):
        self.assert_untouched(*self.reset(FAKE_MOUNTS="bind  /home/me/pgdata"))

    def test_named_volume_next_to_anonymous_is_refused(self):
        self.assert_untouched(*self.reset(FAKE_MOUNTS=f"volume {'a' * 64} /x\nvolume kept /y"))

    def test_unknown_mounts_are_refused(self):
        self.assert_untouched(*self.reset(FAKE_INSPECT_FAIL="1"))
        self.assert_untouched(*self.reset(FAKE_PS_FAIL="1"))

    def test_anonymous_volume_is_reset(self):
        _, calls = self.reset(FAKE_MOUNTS=f"volume {'0a' * 32} /x")
        self.assertIn(f"rm -f {CONTAINER}", calls)

    def test_missing_container_goes_on(self):
        _, calls = self.reset(FAKE_NAMES="salon-dev-db-5999")
        self.assertIn(f"rm -f {CONTAINER}", calls)


if __name__ == "__main__":
    unittest.main()
