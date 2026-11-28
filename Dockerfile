# syntax=docker/dockerfile:1.7

# Build for linux/amd64 -- arm-pyart 2.2.5 publishes a manylinux x86_64 wheel
# and no linux/aarch64 one, so an arm64 build falls back to compiling a 67 MB
# sdist. The FROMs stay arch-neutral so a future multi-arch pass is additive;
# pass the platform on the command line:
#
#   docker build --platform linux/amd64 -t radar:dev .
#
# Context is the REPO ROOT: service/pyproject.toml force-includes ../sites.json
# into the wheel, so the site table must be inside the context.

# ---------------------------------------------------------------- builder ---
FROM ghcr.io/astral-sh/uv:python3.12-bookworm-slim AS builder

# The venv lives at an absolute path that the runtime stage reproduces exactly
# -- a venv's scripts and pyvenv.cfg bake in their own location.
ENV UV_PROJECT_ENVIRONMENT=/app/.venv \
    UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy
# Both caches are populated here and COPYed into the runtime stage, so that a
# first render reads from disk instead of reaching for the network. cartopy
# and matplotlib each resolve their own directory from an env var, and the
# runtime stage sets the same two.
ENV XDG_DATA_HOME=/opt/share \
    MPLCONFIGDIR=/opt/share/matplotlib

WORKDIR /app/service

# Dependencies first, without the project: this layer is invalidated only by a
# lockfile change, not by every source edit.
COPY service/pyproject.toml service/uv.lock ./
RUN --mount=type=cache,target=/root/.cache/uv \
    uv sync --frozen --no-dev --no-install-project

COPY sites.json /app/sites.json
COPY service/README.md ./README.md
COPY service/src ./src
COPY service/scripts ./scripts

# --no-editable: the wheel is built and installed for real, which is what runs
# the force-include that puts sites.json inside the package. An editable
# install would leave the installed package without a site table.
RUN --mount=type=cache,target=/root/.cache/uv \
    uv sync --frozen --no-dev --no-editable

# Warm both caches. Natural Earth shapefiles are downloaded here, deliberately,
# so they are never fetched inside a request; importing pyplot builds the font
# list, which otherwise costs seconds on the first render of every container.
RUN /app/.venv/bin/python scripts/cartopy_cache.py builder \
 && /app/.venv/bin/python -c "import matplotlib.pyplot"

# ---------------------------------------------------------------- runtime ---
FROM python:3.12-slim-bookworm AS runtime

ENV PATH=/app/.venv/bin:$PATH \
    PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    XDG_DATA_HOME=/opt/share \
    MPLCONFIGDIR=/opt/share/matplotlib
# MPLBACKEND is NOT set here. radar_service/__init__.py is the one place the
# process chooses its matplotlib backend; a second copy here is the same
# contract in two places.

RUN useradd --create-home --uid 10001 --shell /usr/sbin/nologin renderer

COPY --from=builder /app/.venv /app/.venv
# 0755, not the builder's root-only 0700: the container may be pinned to an
# arbitrary uid by policy, and every uid has to be able to read these.
COPY --from=builder --chmod=0755 /opt/share /opt/share
COPY --from=builder /app/service/scripts /app/scripts

# matplotlib DISCARDS a cache directory it cannot write to and falls back to a
# fresh temp dir, which rebuilds the font list on every container start -- the
# 0755 above is readable but not writable, so the baked fontlist would never be
# used. 1777, like /tmp: any pinned uid can write, none can clobber another's
# files. cartopy stays read-only; it only ever reads its shapefiles.
RUN chmod 1777 /opt/share/matplotlib

WORKDIR /app

# Assert the COPY landed and is readable under two different uids -- the baked
# in one and an arbitrary policy-pinned one. A cache that is present but
# unreadable would otherwise surface as a failed first render in production.
USER renderer
RUN python /app/scripts/cartopy_cache.py "uid renderer"
USER 65532
RUN python /app/scripts/cartopy_cache.py "uid 65532"
USER renderer

ARG RADAR_SERVICE_VERSION=development
ENV RADAR_SERVICE_VERSION=${RADAR_SERVICE_VERSION}

EXPOSE 8080

# /health touches no dependency and performs no I/O, so it answers in
# milliseconds -- the 10-16s render figure does not apply to it. No curl in a
# slim image; the venv's python is already on PATH.
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD python -c "import os,sys,urllib.request; \
sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:'+os.environ.get('PORT','8080')+'/health', timeout=4).status==200 else 1)"

# The console script from pyproject.toml, calling radar_service.main:run.
# Config.from_env() raises before uvicorn.run(), so a bad value exits non-zero
# instead of starting a service that fails every request. Nothing wraps this
# to retry or to swallow that exit.
ENTRYPOINT ["radar-service"]
