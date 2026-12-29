import os
import subprocess
from pathlib import Path

import pytest


@pytest.mark.parametrize("scenario", ["legacy", "failed", "current", "custom"])
def test_proxmox_update_switches_service_only_after_locked_sync(tmp_path, scenario):
    script = Path("proxmox/sakamoto.sh").read_text()
    updater = script[
        script.index("function update_script()") : script.index("\nstart\n")
    ]
    checkout = tmp_path / "Sakamoto"
    checkout.mkdir()
    (checkout / ".env").write_text("TOKEN=fixture\n")
    (checkout / "data").mkdir()
    database = checkout / "data" / "sakamoto.sqlite"
    database.write_bytes(b"fixture")
    systemd = tmp_path / "systemd"
    override = systemd / "Sakamoto.service.d" / "uv.conf"
    override.parent.mkdir(parents=True)
    override.write_text("[Service]\nEnvironment=KEEP=1\n")
    unit = systemd / "Sakamoto.service"
    current = f"{checkout}/.venv/bin/python main.py"
    command = {"current": current, "custom": "/usr/local/bin/start-bot"}.get(
        scenario, "/usr/bin/pipenv run python main.py"
    )
    unit.write_text(f"[Service]\nExecStart={command}\nRestart=on-failure\n")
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
        env={
            **os.environ,
            "CALLS": str(calls),
            "SYNC_FAILS": str(int(scenario == "failed")),
        },
        capture_output=True,
        text=True,
        timeout=10,
    )
    commands = calls.read_text().splitlines()
    assert "uv sync --locked --no-dev --managed-python" in commands
    assert (result.returncode != 0) == (scenario == "failed"), result.stderr
    expected = current if scenario == "legacy" else command
    assert unit.read_text() == f"[Service]\nExecStart={expected}\nRestart=on-failure\n"
    assert override.read_text() == "[Service]\nEnvironment=KEEP=1\n"
    actions = [c for c in commands if c.startswith("systemctl ")]
    if scenario == "failed":
        assert not actions
    elif scenario == "legacy":
        assert actions == ["systemctl daemon-reload", "systemctl restart Sakamoto"]
    else:
        assert actions == ["systemctl restart Sakamoto"]
    assert (checkout / ".env").read_text() == "TOKEN=fixture\n"
    assert database.read_bytes() == b"fixture"
