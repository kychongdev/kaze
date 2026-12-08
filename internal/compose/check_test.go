package compose

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckFiles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		files   Files
		wantErr string
	}{
		{name: "one service", files: Files{Compose: "services:\n  web:\n    image: nginx\n"}},
		{name: "with an env file", files: Files{Compose: "services: {web: {image: nginx}}", Env: "TAG=1\n"}},
		{name: "only volumes", files: Files{Compose: "volumes: {data: {}}"}},
		{
			name:  "anchors without a build",
			files: Files{Compose: "x-base: &base\n  restart: always\nservices:\n  web:\n    <<: *base\n    image: nginx\n"},
		},
		{name: "empty", files: Files{Compose: " \n"}, wantErr: "is empty"},
		{name: "only a comment", files: Files{Compose: "# nothing\n"}, wantErr: "is empty"},
		{name: "not yaml", files: Files{Compose: "services: [web"}, wantErr: "not valid YAML"},
		{name: "a list at the top", files: Files{Compose: "- web\n"}, wantErr: "must be a mapping"},
		{name: "services as a list", files: Files{Compose: "services: [web]"}, wantErr: "services must be a mapping"},
		{
			name:    "a build section",
			files:   Files{Compose: "services:\n  api:\n    build: .\n"},
			wantErr: `"api" has a build section`,
		},
		{
			name:    "a build merged in from an anchor",
			files:   Files{Compose: "x-base: &base\n  build: .\nservices:\n  api:\n    <<: *base\n"},
			wantErr: `"api" has a build section`,
		},
		{
			name:    "a service that is an alias",
			files:   Files{Compose: "x-api: &api\n  build: .\nservices:\n  api: *api\n"},
			wantErr: `"api" has a build section`,
		},
		{
			name:  "a merge that points at itself",
			files: Files{Compose: "services:\n  web: &web\n    <<: *web\n    image: nginx\n"},
		},
		{
			name:  "a merge that points at the whole file",
			files: Files{Compose: "x-all: &all\n  services:\n    web:\n      <<: *all\n      image: nginx\n<<: *all\n"},
		},
		{
			name:    "a build next to a merge that points at itself",
			files:   Files{Compose: "x-base: &base\n  build: .\nservices:\n  api: &api\n    <<: [*api, *base]\n"},
			wantErr: `"api" has a build section`,
		},
		{name: "merges that share mappings many times over", files: Files{Compose: sharedMerges(40)}},
		{name: "include", files: Files{Compose: "include: [other.yaml]\nservices: {}"}, wantErr: "includes other files"},
		{
			name:    "extends from a file",
			files:   Files{Compose: "services:\n  web:\n    extends: {file: base.yaml, service: web}\n"},
			wantErr: "extends a service in another file",
		},
		{
			name:  "extends in the same file",
			files: Files{Compose: "services:\n  base: {image: nginx}\n  web:\n    extends: {service: base}\n"},
		},
		{
			name:    "a compose file too large",
			files:   Files{Compose: "services: {}\n#" + strings.Repeat("x", 1<<20)},
			wantErr: "compose.yaml file is larger",
		},
		{name: "a binary env file", files: Files{Compose: "services: {}", Env: "A=\x00"}, wantErr: ".env file is not text"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			err := CheckFiles(test.files)
			if test.wantErr == "" {
				assert.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, ErrInvalidFile)

			fileErr, isFileErr := err.(*FileError) //nolint:errorlint // CheckFiles returns it unwrapped
			require.True(t, isFileErr)
			assert.Contains(t, fileErr.Reason, test.wantErr)
		})
	}
}

// sharedMerges is a Compose file with a chain of mappings, each merging
// the one before it twice. Followed naively that is 2^depth lookups.
func sharedMerges(depth int) string {
	var file strings.Builder

	file.WriteString("x-0: &m0\n  restart: always\n")

	for level := 1; level <= depth; level++ {
		fmt.Fprintf(&file, "x-%d: &m%d\n  <<: [*m%d, *m%d]\n", level, level, level-1, level-1)
	}

	fmt.Fprintf(&file, "services:\n  web:\n    <<: *m%d\n    image: nginx\n", depth)

	return file.String()
}
