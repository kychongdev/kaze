package compose

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/kychongdev/kaze/internal/tunnel"
)

// ErrInvalidFile is returned for files Kaze will not deploy. The error is
// a *FileError that says why.
var ErrInvalidFile = errors.New("compose: invalid file")

// FileError says why a file cannot be deployed, in words for the user.
type FileError struct {
	Reason string
}

func (e *FileError) Error() string {
	return "compose: invalid file: " + e.Reason
}

// Is makes errors.Is(err, ErrInvalidFile) true.
func (e *FileError) Is(target error) bool {
	return target == ErrInvalidFile
}

func invalid(format string, args ...any) error {
	return &FileError{Reason: fmt.Sprintf(format, args...)}
}

// CheckFiles checks what can be checked before a deploy: the files are
// small enough and text, the Compose file is YAML with a mapping at the
// top, and nothing needs what Kaze does not send or do. Compose itself
// judges the rest on the server.
//
// Refused are build sections, because Kaze does not build images, and
// include and extends from other files, because only the Compose file and
// the .env file reach the server.
func CheckFiles(files Files) error {
	if strings.TrimSpace(files.Compose) == "" {
		return invalid("The Compose file is empty.")
	}

	for _, file := range []struct{ name, content string }{
		{tunnel.FileCompose, files.Compose},
		{tunnel.FileEnv, files.Env},
	} {
		if len(file.content) > tunnel.MaxCommandFileBytes {
			return invalid("The %s file is larger than 1 MiB.", file.name)
		}

		if !utf8.ValidString(file.content) || strings.ContainsRune(file.content, 0) {
			return invalid("The %s file is not text.", file.name)
		}
	}

	top, err := parseTop(files.Compose)
	if err != nil {
		return err
	}

	if value(top, "include") != nil {
		return invalid("The Compose file includes other files. Kaze sends only the Compose file and the .env file, so put everything in one file.")
	}

	services := value(top, "services")
	if services == nil {
		return nil
	}

	if services.Kind != yaml.MappingNode {
		return invalid("services must be a mapping of service names to services.")
	}

	for i := 0; i+1 < len(services.Content); i += 2 {
		if err := checkService(services.Content[i].Value, resolve(services.Content[i+1])); err != nil {
			return err
		}
	}

	return nil
}

// parseTop parses a Compose file and returns its top-level mapping.
func parseTop(composeFile string) (*yaml.Node, error) {
	var document yaml.Node

	err := yaml.NewDecoder(strings.NewReader(composeFile)).Decode(&document)
	if errors.Is(err, io.EOF) || (err == nil && len(document.Content) == 0) {
		return nil, invalid("The Compose file is empty.")
	}

	if err != nil {
		// The parser's message gives the line, which helps; it repeats no
		// more of the file than the user just sent.
		return nil, invalid("The Compose file is not valid YAML: %s.", strings.TrimPrefix(err.Error(), "yaml: "))
	}

	top := resolve(document.Content[0])
	if top.Kind != yaml.MappingNode {
		return nil, invalid("The Compose file must be a mapping, with services at the top.")
	}

	return top, nil
}

// checkService refuses a service that needs what Kaze does not send or do.
func checkService(name string, service *yaml.Node) error {
	if service.Kind != yaml.MappingNode {
		return nil
	}

	if value(service, "build") != nil {
		return invalid("The service %q has a build section. Kaze does not build images: build and push the image, then use image instead.", name)
	}

	extends := value(service, "extends")
	if extends != nil && extends.Kind == yaml.MappingNode && value(extends, "file") != nil {
		return invalid("The service %q extends a service in another file. Kaze sends only the Compose file and the .env file.", name)
	}

	return nil
}

// value returns the value of a key in a YAML mapping, or nil. Keys merged
// in with << are looked at too.
func value(mapping *yaml.Node, key string) *yaml.Node {
	return lookUp(mapping, key, map[*yaml.Node]bool{})
}

// lookUp is value with the mappings it has looked in already. A merge may
// point back at a mapping it is part of, and many merges may share one
// mapping: each is looked in once, so the search always ends.
func lookUp(mapping *yaml.Node, key string, seen map[*yaml.Node]bool) *yaml.Node {
	if seen[mapping] {
		return nil
	}

	seen[mapping] = true

	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return resolve(mapping.Content[i+1])
		}
	}

	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Tag != "!!merge" {
			continue
		}

		merged := resolve(mapping.Content[i+1])
		if merged == nil {
			continue
		}

		sources := []*yaml.Node{merged}
		if merged.Kind == yaml.SequenceNode {
			sources = merged.Content
		}

		for _, source := range sources {
			if source = resolve(source); source != nil && source.Kind == yaml.MappingNode {
				if found := lookUp(source, key, seen); found != nil {
					return found
				}
			}
		}
	}

	return nil
}

// resolve follows an alias (*name) to the node it names.
func resolve(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		node = node.Alias
	}

	return node
}
