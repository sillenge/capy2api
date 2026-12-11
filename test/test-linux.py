"""Linux service smoke tests; no real accounts or upstream connections."""
import errno
import json
import os
from pathlib import Path
import signal
import shutil
import socket
import subprocess
import tempfile
import time
import unittest
from urllib.request import urlopen

ROOT = Path(__file__).resolve().parents[1]
START = ROOT / "start.sh"


class HeadlessStartup(unittest.TestCase):
    def setUp(self):
        temp = self.enterContext(tempfile.TemporaryDirectory(prefix="capy-no-desktop-"))
        self.cwd = Path(temp)
        self.data = self.cwd / "config with spaces" / "data"
        self.config = self.cwd / "test settings.json"
        self.status = self.data / "pool-status.json"
        self.config.write_text(json.dumps({"host": "127.0.0.1", "port": 0}))
        self.env = os.environ.copy()
        for name in ("DISPLAY", "WAYLAND_DISPLAY", "DBUS_SESSION_BUS_ADDRESS", "CAPY_PROXY_BIN"):
            self.env.pop(name, None)
        self.env.update(CAPY_CONFIG_FILE=str(self.config), CAPY_RELAY_DATA=str(self.data))

    def run_service(self, *args, **kwargs):
        return subprocess.run(
            [START, *args], stdin=subprocess.DEVNULL, capture_output=True, text=True,
            cwd=self.cwd, env=self.env, timeout=10, **kwargs,
        )

    def test_legacy_arguments_are_rejected_before_creating_state(self):
        for arg in ("login", "prepare", "status", "--single", "--pool", "--relogin", "--node", "/missing-node"):
            with self.subTest(arg=arg):
                self.assertEqual(self.run_service(arg).returncode, 2)
                self.assertFalse(self.data.exists())

    def test_legacy_javascript_adapters_are_removed(self):
        for name in ("server.js", "device-worker.js", "login.js", "start.js", "pool.js"):
            with self.subTest(adapter=name):
                self.assertFalse((ROOT / name).exists(), f"旧运行时文件仍存在: {name}")
        for name in ("auth.js", "capy.js", "clienttools.js", "device.js", "gitvm.js", "login-adapter.js", "mailbox.js", "oaitools.js", "platform.js", "realtime.js", "runtime-events.js", "tunnel.js"):
            with self.subTest(adapter=f"lib/{name}"):
                self.assertFalse((ROOT / "lib" / name).exists(), f"旧运行时文件仍存在: lib/{name}")

    def test_service_starts_with_a_path_that_has_no_node(self):
        tools = self.cwd / "bin"
        tools.mkdir()
        # start.sh only needs POSIX sh and dirname; the Go binary must not
        # discover or spawn Node through PATH.
        for command in ("sh", "dirname"):
            target = shutil.which(command)
            self.assertIsNotNone(target, command)
            (tools / command).symlink_to(target)
        env = self.env.copy()
        env["PATH"] = str(tools)
        with subprocess.Popen(
            [START], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, cwd=self.cwd, env=env, text=True,
        ) as child:
            try:
                deadline = time.monotonic() + 10
                while not self.status.exists() and child.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(self.status.exists(), "未生成运行状态文件")
                self.assertIsNone(child.poll(), "服务提前退出")
                self.assertEqual(json.loads(self.status.read_text())["accounts"], [])
            finally:
                child.send_signal(signal.SIGTERM)
                child.communicate(timeout=10)

    def test_port_conflict_fails_without_prompting(self):
        with socket.socket() as busy:
            busy.bind(("127.0.0.1", 0))
            busy.listen()
            self.config.write_text(json.dumps({"port": busy.getsockname()[1]}))
            result = self.run_service()
            self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
            self.assertIn(os.strerror(errno.EADDRINUSE).lower(), result.stderr.lower())

    def test_headless_empty_pool_starts_and_releases_port(self):
        for sig, exit_code in ((signal.SIGINT, 130), (signal.SIGTERM, 143)):
            with self.subTest(signal=sig):
                with subprocess.Popen(
                    [START], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT, cwd=self.cwd, env=self.env, text=True,
                ) as child:
                    try:
                        deadline = time.monotonic() + 10
                        while not self.status.exists() and child.poll() is None and time.monotonic() < deadline:
                            time.sleep(0.05)
                        self.assertTrue(self.status.exists(), "未生成运行状态文件")
                        state = json.loads(self.status.read_text())
                        self.assertEqual(state["pid"], child.pid, "启动器应 exec Go 进程")
                        self.assertEqual(state["accounts"], [])
                        port = state["port"]
                        with urlopen(f"http://127.0.0.1:{port}/admin/api/session", timeout=3) as response:
                            self.assertEqual(json.load(response), {"setup": True, "authenticated": False})
                        child.send_signal(sig)
                        output, _ = child.communicate(timeout=10)
                        self.assertEqual(child.returncode, exit_code, output)
                        self.assertIn("/admin#setup=", output)
                        self.assertNotIn("请选择", output)
                        self.assertNotIn("浏览器登录", output)
                        self.assertFalse(self.status.exists())
                        with socket.socket() as released:
                            released.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                            released.bind(("127.0.0.1", port))
                    finally:
                        if child.poll() is None:
                            child.terminate()
                            try:
                                child.communicate(timeout=10)
                            except subprocess.TimeoutExpired:
                                child.kill()
                                child.communicate()


if __name__ == "__main__":
    unittest.main(verbosity=2)
