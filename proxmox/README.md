# Proxmox LXC deployment

Run this on the Proxmox host to create an unprivileged Debian 13 LXC and install Sakamoto:

```bash
bash -c "$(wget -qO- https://raw.githubusercontent.com/taichikuji/Sakamoto/main/proxmox/sakamoto.sh)"
```

The installer uses [community-scripts](https://github.com/community-scripts/ProxmoxVE), defaults to 2 CPU cores, 1 GB RAM, and 4 GB disk, installs Python 3.14 and Sakamoto at `/opt/Sakamoto`, and enables (without starting) `Sakamoto.service`. uv provisions Python and installs runtime packages from `uv.lock` into `/opt/Sakamoto/.venv`. The service runs that environment's Python directly, without resolving or installing packages at startup.

## Finish setup

```bash
pct enter <CTID>
nano /opt/Sakamoto/.env
systemctl start Sakamoto
systemctl status Sakamoto
```

Replace the placeholder `TOKEN`; `STEAM_TOKEN` is optional.

## Update

Re-run the installer for an existing container. Its updater upgrades Debian, refreshes uv and Python 3.14, pulls the repository, runs `uv sync --locked --no-dev --managed-python`, and restarts `Sakamoto.service`. On older installations it replaces only the original installer’s `ExecStart` line and reloads systemd. Custom start commands and drop-ins are preserved. If you maintain a custom launcher, point it at `/opt/Sakamoto/.venv/bin/python`. The `.env` file and application data are retained. Standard [community-scripts LXC updates](https://github.com/community-scripts/ProxmoxVE) remain compatible for system updates.
