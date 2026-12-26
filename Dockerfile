FROM python:3.14-slim AS builder

WORKDIR /usr/src/app

# To restore QuickJS support for yt-dlp, add yt-dlp-ejs and uncomment this and
# the runtime COPY below.
# RUN apt-get update -y && \
#     apt-get install -y --no-install-recommends quickjs && \
#     rm -rf /var/lib/apt/lists/*
RUN pip install --no-cache-dir pipenv

COPY Pipfile Pipfile.lock ./
RUN pipenv requirements --hash > requirements.txt

FROM python:3.14-slim

# Keep unbuffered if want more logs, keep buffered if want more performance
ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    SAKAMOTO_HEALTH_FILE=/tmp/sakamoto-health

WORKDIR /usr/src/app

# Apply Debian security updates not yet in the slim base image.
RUN apt-get update && \
    apt-get install -y --no-install-recommends --only-upgrade libzstd1 login.defs passwd && \
    rm -rf /var/lib/apt/lists/*

RUN --mount=type=bind,from=builder,source=/usr/src/app/requirements.txt,target=/tmp/requirements.txt \
    pip install --no-cache-dir --no-compile --require-hashes -r /tmp/requirements.txt && \
    python -m pip uninstall -y pip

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
