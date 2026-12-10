package compose

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestImagesOf(t *testing.T) {
	t.Parallel()

	files := Files{
		Compose: `
x-base: &base
  image: redis:7
services:
  web:
    image: ghcr.io/acme/web:${TAG}
  worker:
    image: "ghcr.io/acme/worker:${WORKER_TAG:-stable}"
  cache:
    <<: *base
  db:
    image: postgres:$PG
  unknown:
    image: app:${NOPE}
  none:
    command: sleep 1
`,
		Env: "# tags\nTAG=1.4\nexport PG=\"17\"\n",
	}

	assert.Equal(t, []string{"ghcr.io/acme/web:1.4", "ghcr.io/acme/worker:stable", "redis:7", "postgres:17"}, ImagesOf(files))
	assert.Empty(t, ImagesOf(Files{Compose: "not: [valid"}))
}
