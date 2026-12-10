package compose

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"go.yaml.in/yaml/v3"
)

// variablePattern finds ${NAME}, ${NAME:-default}, ${NAME-default} and
// $NAME in a Compose file's values.
var variablePattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?-)([^}]*))?\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// CurrentImages returns the images the current version of each project on
// a server names, so a cleanup keeps them while the project is down.
func (s *Service) CurrentImages(ctx context.Context, serverID uuid.UUID) ([]string, error) {
	rows, err := s.queries.ListCurrentProjectVersionsOfServer(ctx, serverID)
	if err != nil {
		return nil, fmt.Errorf("listing the current project versions of a server: %w", err)
	}

	var images []string

	for _, row := range rows {
		files, err := s.open(row)
		if err != nil {
			return nil, err
		}

		images = append(images, ImagesOf(files)...)
	}

	return images, nil
}

// ImagesOf returns the image names a project's services name, with the
// variables of its .env file put in. A name that still holds a variable
// Kaze cannot know is left out.
func ImagesOf(files Files) []string {
	top, err := parseTop(files.Compose)
	if err != nil {
		return nil
	}

	services := value(top, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil
	}

	env := parseEnv(files.Env)

	var images []string

	for i := 1; i < len(services.Content); i += 2 {
		service := resolve(services.Content[i])
		if service == nil || service.Kind != yaml.MappingNode {
			continue
		}

		image := value(service, "image")
		if image == nil || image.Kind != yaml.ScalarNode {
			continue
		}

		name, isKnown := interpolate(image.Value, env)
		if isKnown && name != "" {
			images = append(images, name)
		}
	}

	return images
}

// parseEnv reads KEY=VALUE lines, as Compose reads a .env file.
func parseEnv(content string) map[string]string {
	env := map[string]string{}

	for line := range strings.Lines(content) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, hasValue := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !hasValue {
			continue
		}

		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}

		env[strings.TrimSpace(key)] = value
	}

	return env
}

// interpolate puts the variables in. isKnown is false when one is neither
// in env nor has a default.
func interpolate(text string, env map[string]string) (string, bool) {
	text = strings.ReplaceAll(text, "$$", "\x00")
	isKnown := true

	result := variablePattern.ReplaceAllStringFunc(text, func(match string) string {
		parts := variablePattern.FindStringSubmatch(match)

		name, operator, fallback := parts[1], parts[2], parts[3]
		if name == "" {
			name = parts[4]
		}

		// Only the .env file counts: the server's own environment is not
		// Kaze's to know.
		value, isSet := env[name]

		switch {
		case operator == ":-" && value == "", operator == "-" && !isSet:
			return fallback
		case !isSet:
			isKnown = false

			return ""
		default:
			return value
		}
	})

	return strings.ReplaceAll(result, "\x00", "$"), isKnown
}
