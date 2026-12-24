# The AI step without a laptop: Antigravity CLI (agy) and the radar's MCP server in one container.
# Build opportunity-radar:local first. No tokens get in here: only the database and the goals file.
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl tzdata && rm -rf /var/lib/apt/lists/*
# the official installer checks the SHA-512 of the download; rebuild with --no-cache to update agy
RUN curl -fsSL https://antigravity.google/cli/install.sh -o /tmp/install.sh \
    && HOME=/tmp bash /tmp/install.sh --dir /usr/local/bin && rm -rf /tmp/install.sh /tmp/.cache /tmp/.gemini
COPY --from=opportunity-radar:local /app/radar /usr/local/bin/radar
COPY entrypoint.sh settings.json mcp_config.json prompt.md /app/
RUN mkdir -p /work && chmod -R a+rX /app /work /usr/local/bin
# HOME is a mounted folder: it keeps the Google login
ENV HOME=/home/agy TZ=Europe/Kyiv RADAR_DB=/data/radar.db RADAR_GOALS_FILE=/config/goals.md
WORKDIR /work
USER 1000:1000
ENTRYPOINT ["/app/entrypoint.sh"]
