#!/usr/bin/env bash
# Tests for director-watch and login-expiry --expiry; loopback and temp dirs only.
set -euo pipefail
exec python3 -B "$(dirname "$0")/verify-director-watch.py"
