package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"

	"github.com/kychongdev/kaze/internal/api/openapi"
	"github.com/kychongdev/kaze/internal/sshinstall"
)

const (
	// defaultSSHPort is the port asked for when none is given.
	defaultSSHPort = 22

	eventStep   = "step"
	eventServer = "server"
)

// GetSetupScript answers the saved setup script, or an empty one.
func (s *Server) GetSetupScript(
	ctx context.Context,
	_ openapi.GetSetupScriptRequestObject,
) (openapi.GetSetupScriptResponseObject, error) {
	script, err := s.settings.SetupScript(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.GetSetupScript200JSONResponse{Script: script}, nil
}

// SetSetupScript saves the setup script, or removes it when it is empty.
func (s *Server) SetSetupScript(
	ctx context.Context,
	request openapi.SetSetupScriptRequestObject,
) (openapi.SetSetupScriptResponseObject, error) {
	script := request.Body.Script

	// A script of only spaces is no script.
	if strings.TrimSpace(script) == "" {
		script = ""
	}

	if script == "" {
		auditDetail(ctx, "removed", true)
	} else {
		auditDetail(ctx, "sha256", scriptHash(script))
	}

	if err := s.settings.SetSetupScript(ctx, script); err != nil {
		return nil, err
	}

	return openapi.SetSetupScript200JSONResponse{Script: script}, nil
}

func scriptHash(script string) string {
	sum := sha256.Sum256([]byte(script))

	return hex.EncodeToString(sum[:])
}

// ReadSSHHostKey connects to a server without logging in and answers its
// host key, for the user to compare before installing.
func (s *Server) ReadSSHHostKey(
	ctx context.Context,
	request openapi.ReadSSHHostKeyRequestObject,
) (openapi.ReadSSHHostKeyResponseObject, error) {
	target := sshinstall.Target{Host: request.Body.Host, Port: valueOr(request.Body.Port, defaultSSHPort)}

	auditTarget(ctx, auditKindGroup, request.Id)
	auditDetail(ctx, "address", target.Host+":"+strconv.Itoa(target.Port))

	key, err := sshinstall.ReadHostKey(ctx, target)
	if err != nil {
		return nil, err
	}

	auditDetail(ctx, "fingerprint", key.Fingerprint)

	return openapi.ReadSSHHostKey200JSONResponse{Algorithm: key.Algorithm, Fingerprint: key.Fingerprint}, nil
}

// InstallAgentOverSSH installs an agent on a server and adds the server to
// the group. It goes on when the client leaves: a run stopped half way
// would leave the server with a binary and no agent.
func (s *Server) InstallAgentOverSSH(
	ctx context.Context,
	request openapi.InstallAgentOverSSHRequestObject,
) (openapi.InstallAgentOverSSHResponseObject, error) {
	user, _ := currentUser(ctx)
	body := request.Body
	access := sshAccess(openapi.SSHAccess{
		Host: body.Host, Port: body.Port, User: body.User, Fingerprint: body.Fingerprint,
		Password: body.Password, PrivateKey: body.PrivateKey, Passphrase: body.Passphrase,
		SudoPassword: body.SudoPassword,
	})

	// The login itself never goes into the audit log.
	auditTarget(ctx, auditKindGroup, request.Id)
	auditDetail(ctx, "server_name", body.ServerName)
	auditSSHAccess(ctx, access)

	script := ""

	if valueOr(body.RunSetupScript, false) {
		saved, err := s.settings.SetupScript(ctx)
		if err != nil {
			return nil, err
		}

		if saved == "" {
			return nil, newProblem(http.StatusConflict,
				"No setup script is saved. A superadmin saves one on the Setup script page.")
		}

		script = saved
		// Which script ran, without its text, which may hold anything.
		auditDetail(ctx, "setup_script_sha256", scriptHash(script))
	}

	return s.streamToEnd(ctx, func(send sendFunc) error {
		server, err := s.ssh.Install(context.WithoutCancel(ctx), sshinstall.InstallParams{
			Access:      access,
			GroupID:     request.Id,
			ServerName:  body.ServerName,
			CreatedBy:   &user.ID,
			SetupScript: script,
		}, sendSSHStep(send))
		if err != nil {
			return err
		}

		auditDetail(ctx, "server_id", server.ID)

		return send(eventDone, openapi.SSHInstalled{ServerId: server.ID, ServerName: server.Name})
	}), nil
}

// RepairAgentOverSSH replaces the agent of a server Kaze knows, for one
// that cannot be upgraded through its own connection.
func (s *Server) RepairAgentOverSSH(
	ctx context.Context,
	request openapi.RepairAgentOverSSHRequestObject,
) (openapi.RepairAgentOverSSHResponseObject, error) {
	server := serverFrom(ctx)
	access := sshAccess(*request.Body)

	auditSSHAccess(ctx, access)

	return s.streamToEnd(ctx, func(send sendFunc) error {
		err := s.ssh.Repair(context.WithoutCancel(ctx), sshinstall.RepairParams{
			Access: access,
			Server: server,
		}, sendSSHStep(send))
		if err != nil {
			return err
		}

		return send(eventDone, struct{}{})
	}), nil
}

func sshAccess(body openapi.SSHAccess) sshinstall.Access {
	login := sshinstall.Login{
		User:         body.User,
		Password:     valueOr(body.Password, ""),
		SudoPassword: valueOr(body.SudoPassword, ""),
	}

	if key := valueOr(body.PrivateKey, ""); key != "" {
		login.PrivateKey = []byte(key)
		login.Passphrase = []byte(valueOr(body.Passphrase, ""))
	}

	return sshinstall.Access{
		Target:      sshinstall.Target{Host: body.Host, Port: cmp.Or(valueOr(body.Port, 0), defaultSSHPort)},
		Login:       login,
		Fingerprint: body.Fingerprint,
	}
}

// auditSSHAccess writes where Kaze logged in and as whom, and how, but
// never the password or the key.
func auditSSHAccess(ctx context.Context, access sshinstall.Access) {
	method := "password"
	if len(access.Login.PrivateKey) > 0 {
		method = "key"
	}

	auditDetail(ctx, "address", access.Target.Host+":"+strconv.Itoa(access.Target.Port))
	auditDetail(ctx, "user", access.Login.User)
	auditDetail(ctx, "login", method)
	auditDetail(ctx, "fingerprint", access.Fingerprint)
}

// sendSSHStep passes each step of a run on to the client. A client that
// left misses them; the run goes on.
func sendSSHStep(send sendFunc) sshinstall.Report {
	return func(progress sshinstall.Progress) {
		if progress.Output != "" {
			_ = send(eventOutput, openapi.SSHOutput{Text: progress.Output})

			return
		}

		step := openapi.SSHStep{Step: openapi.SSHStepStep(progress.Step), Done: progress.IsDone}
		if progress.Detail != "" {
			step.Detail = &progress.Detail
		}

		_ = send(eventStep, step)
	}
}
