#!/bin/sh
# The MCP list is written fresh every time: only the radar's own server, whatever agy saved before.
set -e
mkdir -p "$HOME/.gemini/config"
cp /app/mcp_config.json "$HOME/.gemini/config/mcp_config.json"
[ "$1" != run ] || exec agy --settings /app/settings.json --model "${AI_MODEL:-gemini-4-neon-medium}" \
	--output-format json --print-timeout 10m -p "$(cat /app/prompt.md)"
exec agy "$@"
