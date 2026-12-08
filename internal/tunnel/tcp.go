package tunnel

import "regexp"

// TCPHeader is the header of a tcp stream: the container port Kaze wants
// to reach. The stream then carries raw bytes both ways.
type TCPHeader struct {
	// Container is the name or ID of a container on the server.
	Container string `json:"container"`
	// Port is the port inside the container.
	Port uint16 `json:"port"`
}

// containerRefPattern is what Docker accepts as a container name or ID.
var containerRefPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)

// IsValid reports whether the header names a container the way Docker
// would and a port that can exist.
func (h TCPHeader) IsValid() bool {
	return h.Port != 0 && containerRefPattern.MatchString(h.Container)
}
