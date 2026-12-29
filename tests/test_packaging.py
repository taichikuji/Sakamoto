import os
import subprocess
from pathlib import Path

import pytest


@pytest.mark.parametrize("sync_fails", [False, True])
def test_proxmox_update_switches_service_only_after_locked_sync(tmp_path, sync_fails):
    script = Path("proxmox/sakamoto.sh").read_text()
    updater = (
        "function update_script() {"
        + script.split("function update_script() {", 1)[1].split("\nstart\n", 1)[0]
    )
    checkout = tmp_path / "Sakamoto"
    checkout.mkdir()
    (checkout / ".env").write_text("TOKEN=fixture\n")
    (checkout / "data").mkdir()
    database = checkout / "data" / "sakamoto.sqlite"
    database.write_bytes(b"fixture")
    systemd = tmp_path / "systemd"
    updater = updater.replace("/opt/Sakamoto", str(checkout)).replace(
        "/etc/systemd/system", str(systemd)
    )
    calls = tmp_path / "calls"
    mocks = """
set -e
APP=Sakamoto
STD=
for name in header_info check_container_storage check_container_resources msg_info msg_ok; do
    eval "$name() { :; }"
done
apt-get() { :; }
git() { printf 'git %s\\n' "$*" >> "$CALLS"; }
curl() { printf 'exit 0\\n'; }
export -f curl
uv() {
    printf 'uv %s\\n' "$*" >> "$CALLS"
    if [[ "$1" == sync && "$SYNC_FAILS" == 1 ]]; then return 1; fi
}
systemctl() { printf 'systemctl %s\\n' "$*" >> "$CALLS"; }
"""
    result = subprocess.run(
        ["bash", "-c", mocks + updater + "\nupdate_script\n"],
        env={**os.environ, "CALLS": str(calls), "SYNC_FAILS": str(int(sync_fails))},
        capture_output=True,
        text=True,
        timeout=10,
    )
    unit = systemd / "Sakamoto.service.d" / "uv.conf"
    commands = calls.read_text().splitlines()
    assert "uv sync --locked --no-dev --managed-python" in commands
    if sync_fails:
        assert result.returncode != 0
        assert not unit.exists()
        assert not any(command.startswith("systemctl ") for command in commands)
    else:
        assert result.returncode == 0, result.stderr
        assert unit.read_text() == (
            f"[Service]\nExecStart=\nExecStart={checkout}/.venv/bin/python main.py\n"
        )
        assert commands[-2:] == [
            "systemctl daemon-reload",
            "systemctl restart Sakamoto",
        ]
    assert (checkout / ".env").read_text() == "TOKEN=fixture\n"
    assert database.read_bytes() == b"fixture"
