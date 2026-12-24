# opportunity-radar: Go binary + Python (ml/ scripts). Secrets and data are mounted, never copied in.
FROM golang:1.26-alpine AS go
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /radar ./cmd/radar

FROM python:3.13-slim
COPY --from=ghcr.io/astral-sh/uv:0.9 /uv /usr/local/bin/uv
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata && rm -rf /var/lib/apt/lists/*
WORKDIR /app
# UV_NO_SYNC: "uv run" uses the environment built here and never downloads anything at run time
ENV UV_PYTHON_DOWNLOADS=never UV_LINK_MODE=copy UV_CACHE_DIR=/tmp/uv MPLCONFIGDIR=/tmp/mpl \
    PYTHONDONTWRITEBYTECODE=1 HOME=/home/radar TZ=Europe/Kyiv PATH=/app:/usr/local/bin:/usr/bin:/bin
COPY ml/pyproject.toml ml/uv.lock ml/
RUN uv sync --project ml --frozen --no-dev --compile-bytecode && rm -rf /tmp/uv
# fixed here, so a laptop path in secrets.env cannot get in
ENV UV_NO_SYNC=1 RADAR_ML_DIR=/app/ml RADAR_DB=/home/radar/.local/share/opportunity-radar/radar.db
COPY ml/ ml/
COPY --from=go /radar /app/radar
RUN mkdir -p /home/radar/.config/opportunity-radar /home/radar/.local/share/opportunity-radar \
    && chmod -R a+rX /app /home/radar
# the real uid comes from compose (RADAR_UID): secrets.env is 0600, only its owner reads it
USER 1000:1000
ENTRYPOINT ["radar"]
