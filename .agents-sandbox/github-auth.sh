#!/bin/sh
set -e
if [ -n "${GH_TOKEN:-}" ]; then
  # Optional, for processes that start without GH_TOKEN but share this user's
  # home (env -i, cron, service managers): store the token in gh's config. gh
  # refuses `auth login` while GH_TOKEN is set, so clear it for this one call.
  printf '%s\n' "$GH_TOKEN" | GH_TOKEN='' GITHUB_TOKEN='' gh auth login --with-token || true
  gh auth setup-git
fi
