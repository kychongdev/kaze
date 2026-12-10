package sshinstall

// Kind says what went wrong, so the API can pick a status.
type Kind int

const (
	// KindUnreachable means the server could not be reached, or the connection
	// broke.
	KindUnreachable Kind = iota + 1
	// KindHostKey means the host key was not the one confirmed.
	KindHostKey
	// KindLogin means the login was refused or could not be used.
	KindLogin
	// KindMachine means the server is not ready for an agent, such as having
	// no Docker, or it is not the server that was meant.
	KindMachine
	// KindFailed means a step ran on the server and failed.
	KindFailed
)

// Error is a failure whose message can be shown to the user. It never
// holds a password, a key or a token.
type Error struct {
	Kind    Kind
	Message string
}

func (e *Error) Error() string {
	return e.Message
}

func newError(kind Kind, message string) *Error {
	return &Error{Kind: kind, Message: message}
}
