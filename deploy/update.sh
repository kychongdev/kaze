#!/bin/sh
# Builds Kaze from the newest code of this checkout, or pulls the image
# named by KAZE_IMAGE in .env, and (re)starts it. Use it
# for the first start and for every update. Run it from anywhere.
#
# The build is named after the commit (git describe), so the dashboard can
# tell which agents run an older version and offer to upgrade them.
set -eu

cd "$(dirname "$0")"

# KAZE_IMAGE in .env means "run the image CI pushed": pull it, build nothing.
KAZE_IMAGE=$(sed -n 's/^KAZE_IMAGE=//p' .env 2>/dev/null | tail -n 1)

# The checkout is updated in both cases: compose.yaml and the Caddyfile
# come from it, whichever way the image is made. Only a copy of this folder
# that is not a git checkout, running a pulled image, is left as it is.
if [ "${1:-}" != "--no-pull" ]; then
	if [ -z "$KAZE_IMAGE" ] || git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
		git pull --ff-only
	else
		echo "Not a git checkout: compose.yaml and the Caddyfile stay as they are."
	fi
fi

if [ -n "$KAZE_IMAGE" ]; then
	echo "Pulling $KAZE_IMAGE"
	docker compose pull kaze
	docker compose up -d --no-build
	echo "Kaze is running $KAZE_IMAGE. Upgrade agents from each server's page."
	exit 0
fi

KAZE_VERSION=$(git describe --tags --always --dirty)
KAZE_COMMIT=$(git rev-parse --short HEAD)
KAZE_DATE=$(git log -1 --format=%cI)
export KAZE_VERSION KAZE_COMMIT KAZE_DATE

echo "Building Kaze $KAZE_VERSION"
docker compose up -d --build

echo "Kaze $KAZE_VERSION is running. Upgrade agents from each server's page."
