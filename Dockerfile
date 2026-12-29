FROM python:3.14-slim AS builder

WORKDIR /usr/src/app
ENV UV_LINK_MODE=copy UV_PYTHON_DOWNLOADS=never

COPY --from=ghcr.io/astral-sh/uv:0.14.0 /uv /usr/local/bin/uv

# To restore QuickJS support for yt-dlp, add yt-dlp-ejs and uncomment this and
# the runtime COPY below.
# RUN apt-get update -y && \
#     apt-get install -y --no-install-recommends quickjs && \
#     rm -rf /var/lib/apt/lists/*
COPY pyproject.toml uv.lock ./
RUN --mount=type=cache,target=/root/.cache/uv uv sync --locked --no-dev

FROM python:3.14-slim

# Keep unbuffered if want more logs, keep buffered if want more performance
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    SAKAMOTO_HEALTH_FILE=/tmp/sakamoto-health \
    PATH="/usr/src/app/.venv/bin:$PATH"

WORKDIR /usr/src/app

# Apply Debian security updates not yet in the slim base image.
RUN apt-get update && \
    apt-get install -y --no-install-recommends --only-upgrade libzstd1 login.defs passwd && \
    rm -rf /var/lib/apt/lists/* && \
    python -m pip uninstall -y pip

COPY --from=builder /usr/src/app/.venv ./.venv

COPY --from=mwader/static-ffmpeg:9.1 /ffmpeg /usr/local/bin/ffmpeg
# COPY --from=builder /usr/bin/qjs /usr/local/bin/qjs

RUN groupadd --gid 10001 sakamoto && \
    useradd --uid 10001 --gid sakamoto --create-home --shell /usr/sbin/nologin sakamoto && \
    mkdir -p data && \
    chown sakamoto:sakamoto data

COPY --chown=sakamoto:sakamoto main.py ./
COPY --chown=sakamoto:sakamoto extensions ./extensions/

USER sakamoto

# Docker marks a disconnected or stalled bot unhealthy; this does not restart it.
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
  CMD ["python", "-c", "import os, sys, time; from pathlib import Path; p = Path(os.environ['SAKAMOTO_HEALTH_FILE']); sys.exit(not (p.is_file() and 0 <= time.time() - p.stat().st_mtime < 45))"]

CMD ["python", "./main.py"]
