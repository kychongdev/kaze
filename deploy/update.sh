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

if [ -n "$KAZE_IMAGE" ]; then
	echo "Pulling $KAZE_IMAGE"
	docker compose pull kaze
	docker compose up -d --no-build
	echo "Kaze is running $KAZE_IMAGE. Upgrade agents from each server's page."
	exit 0
fi

if [ "${1:-}" != "--no-pull" ]; then
	git pull --ff-only
fi

KAZE_VERSION=$(git describe --tags --always --dirty)
KAZE_COMMIT=$(git rev-parse --short HEAD)
KAZE_DATE=$(git log -1 --format=%cI)
export KAZE_VERSION KAZE_COMMIT KAZE_DATE

echo "Building Kaze $KAZE_VERSION"
docker compose up -d --build

echo "Kaze $KAZE_VERSION is running. Upgrade agents from each server's page."
