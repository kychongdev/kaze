package agent

import (
	"bufio"
	"bytes"
	"os"
	"runtime"
	"strings"
)

// hostFacts is what the agent tells Kaze about its machine when it enrolls.
// Kaze asks Docker for the same facts once the agent is connected; these
// are for the time before that, and for servers where Docker is not
// running.
type hostFacts struct {
	hostname string
	os       string
	arch     string
	kernel   string
}

func readHostFacts() hostFacts {
	// A machine that cannot say its own name is still worth enrolling.
	hostname, _ := os.Hostname()

	return hostFacts{
		hostname: hostname,
		os:       readOSName(),
		arch:     runtime.GOARCH,
		kernel:   readKernel(),
	}
}

// readOSName returns the distribution's own name, such as "Ubuntu 24.04.1
// LTS", or the plain operating system name when the machine has no
// os-release file.
func readOSName() string {
	raw, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}

	if name := parseOSRelease(raw); name != "" {
		return name
	}

	return runtime.GOOS
}

// parseOSRelease returns the PRETTY_NAME of an os-release file.
func parseOSRelease(raw []byte) string {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		value, isPrettyName := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "PRETTY_NAME=")
		if isPrettyName {
			return strings.Trim(value, `"'`)
		}
	}

	return ""
}

func readKernel() string {
	raw, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(raw))
}
