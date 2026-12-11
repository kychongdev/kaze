package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
)

// The kinds of channel.
const (
	// KindWebhook posts Kaze's own JSON to any address.
	KindWebhook = "webhook"
	// KindSlack posts to a Slack incoming webhook, or anything that takes
	// the same JSON, such as Mattermost.
	KindSlack = "slack"
	// KindDiscord posts to a Discord webhook.
	KindDiscord = "discord"
	// KindTelegram sends through a Telegram bot to one chat.
	KindTelegram = "telegram"
	// KindEmail sends email through the SMTP server Kaze is set up with.
	KindEmail = "email"
)

// maxAddresses is how many email addresses one channel may have.
const maxAddresses = 20

// maxURLLength keeps a stored address to a sane size.
const maxURLLength = 2048

// maxDiscordLength is the most Discord takes in one message.
const maxDiscordLength = 2000

var (
	telegramTokenPattern = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,100}$`)
	telegramChatPattern  = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$`)
)

// ChannelParams describes a channel to create. Which fields count depends
// on Kind: URL for the webhooks, BotToken and ChatID for Telegram,
// Addresses for email.
type ChannelParams struct {
	Name      string
	Kind      string
	URL       string
	BotToken  string
	ChatID    string
	Addresses []string
}

// ChannelUpdate changes a channel. Nil fields keep their value, so a secret
// does not have to be entered again to rename a channel. The kind cannot
// change.
type ChannelUpdate struct {
	Name      *string
	URL       *string
	BotToken  *string
	ChatID    *string
	Addresses []string
}

// channelConfig is what is stored, encrypted, for a channel.
type channelConfig struct {
	URL       string   `json:"url,omitempty"`
	BotToken  string   `json:"bot_token,omitempty"` // #nosec G117 -- stored encrypted, never sent to the dashboard
	ChatID    string   `json:"chat_id,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
}

func isChannelKind(kind string) bool {
	switch kind {
	case KindWebhook, KindSlack, KindDiscord, KindTelegram, KindEmail:
		return true
	default:
		return false
	}
}

// checkConfig checks the settings of a channel of the given kind and
// returns what the dashboard may show of them.
func (s *Service) checkConfig(kind string, config channelConfig) (target string, err error) {
	switch kind {
	case KindWebhook, KindSlack, KindDiscord:
		return checkWebhookURL(config.URL)
	case KindTelegram:
		if !telegramTokenPattern.MatchString(config.BotToken) {
			return "", invalid("The bot token looks like 123456789:AA… and comes from @BotFather.")
		}

		if !telegramChatPattern.MatchString(config.ChatID) {
			return "", invalid("The chat ID is a number, such as -1001234567890, or a channel name such as @ops_alerts.")
		}

		return "chat " + config.ChatID, nil
	case KindEmail:
		if s.mailer == nil {
			return "", ErrEmailOff
		}

		return checkAddresses(config.Addresses)
	default:
		return "", invalid("The kind of channel must be webhook, slack, discord, telegram or email.")
	}
}

func checkWebhookURL(raw string) (string, error) {
	if raw == "" || len(raw) > maxURLLength {
		return "", invalid("Enter the webhook's address.")
	}

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", invalid("The webhook's address must start with https:// or http://.")
	}

	if parsed.User != nil {
		return "", invalid("Put no user name or password in the webhook's address.")
	}

	return parsed.Hostname(), nil
}

func checkAddresses(addresses []string) (string, error) {
	if len(addresses) == 0 || len(addresses) > maxAddresses {
		return "", invalid(fmt.Sprintf("Enter between 1 and %d email addresses.", maxAddresses))
	}

	for _, address := range addresses {
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address || parsed.Name != "" {
			return "", invalid(fmt.Sprintf("%q is not an email address.", address))
		}
	}

	return strings.Join(addresses, ", "), nil
}

// cleanConfig drops what does not belong to the kind and trims what was
// typed.
func cleanConfig(kind string, config channelConfig) channelConfig {
	switch kind {
	case KindWebhook, KindSlack, KindDiscord:
		return channelConfig{URL: strings.TrimSpace(config.URL)}
	case KindTelegram:
		return channelConfig{BotToken: strings.TrimSpace(config.BotToken), ChatID: strings.TrimSpace(config.ChatID)}
	case KindEmail:
		addresses := make([]string, 0, len(config.Addresses))
		for _, address := range config.Addresses {
			if trimmed := strings.TrimSpace(address); trimmed != "" {
				addresses = append(addresses, trimmed)
			}
		}

		return channelConfig{Addresses: addresses}
	default:
		return channelConfig{}
	}
}

// deliver sends one notification to one channel.
func (s *Service) deliver(ctx context.Context, kind string, config channelConfig, note Notification) error {
	switch kind {
	case KindWebhook:
		return s.post(ctx, config.URL, webhookBody(note))
	case KindSlack:
		return s.post(ctx, config.URL, map[string]string{"text": note.Text()})
	case KindDiscord:
		return s.post(ctx, config.URL, map[string]any{
			"content":          truncate(note.Text(), maxDiscordLength),
			"allowed_mentions": map[string]any{"parse": []string{}},
		})
	case KindTelegram:
		return s.post(ctx, s.telegramBase+"/bot"+config.BotToken+"/sendMessage", map[string]any{
			"chat_id":                  config.ChatID,
			"text":                     note.Text(),
			"disable_web_page_preview": true,
		})
	case KindEmail:
		if s.mailer == nil {
			return ErrEmailOff
		}

		return s.mailer.Send(ctx, config.Addresses, note.Subject(), note.Text())
	default:
		return fmt.Errorf("alerts: unknown channel kind %q", kind)
	}
}

// webhookPayload is what a generic webhook gets. Its fields are part of
// Kaze's interface: add to them, never rename.
type webhookPayload struct {
	Event  string        `json:"event"`
	Rule   *webhookRule  `json:"rule,omitempty"`
	Server *webhookThing `json:"server,omitempty"`
	Check  *webhookThing `json:"check,omitempty"`
	// Container names the container of an alert about one. Containers are
	// named, not identified: a redeploy gives a container a new ID.
	Container  *webhookContainer `json:"container,omitempty"`
	Deploy     *webhookHook      `json:"deploy,omitempty"`
	Cleanup    *webhookPlan      `json:"cleanup,omitempty"`
	Backup     *webhookPlan      `json:"backup,omitempty"`
	Message    string            `json:"message"`
	Text       string            `json:"text"`
	StartedAt  string            `json:"started_at,omitempty"`
	ResolvedAt string            `json:"resolved_at,omitempty"`
	URL        string            `json:"url,omitempty"`
}

type webhookRule struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type webhookThing struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type webhookContainer struct {
	Name string `json:"name"`
}

// webhookHook names the project and the hook of a failed deploy.
type webhookHook struct {
	Project string `json:"project"`
	Hook    string `json:"hook"`
}

// webhookPlan names the plan of a failed cleanup.
type webhookPlan struct {
	Plan string `json:"plan"`
}

func webhookBody(note Notification) webhookPayload {
	payload := webhookPayload{
		Event:   "alert." + note.State,
		Message: note.Message,
		Text:    note.Text(),
		URL:     note.URL,
	}

	if note.State == StateDeployFailed {
		payload.Event = "deploy.failed"
		payload.Server = &webhookThing{ID: note.ServerID.String(), Name: note.ServerName}
		payload.Deploy = &webhookHook{Project: note.Project, Hook: note.Hook}
		payload.StartedAt = note.StartedAt.UTC().Format(timeFormat)

		return payload
	}

	if note.State == StateCleanupFailed {
		payload.Event = "cleanup.failed"
		payload.Server = &webhookThing{ID: note.ServerID.String(), Name: note.ServerName}
		payload.Cleanup = &webhookPlan{Plan: note.Plan}
		payload.StartedAt = note.StartedAt.UTC().Format(timeFormat)

		return payload
	}

	if note.State == StateBackupFailed {
		payload.Event = "backup.failed"
		payload.Server = &webhookThing{ID: note.ServerID.String(), Name: note.ServerName}
		payload.Backup = &webhookPlan{Plan: note.Plan}
		payload.StartedAt = note.StartedAt.UTC().Format(timeFormat)

		return payload
	}

	if note.State != StateTest {
		payload.Rule = &webhookRule{ID: note.RuleID.String(), Name: note.RuleName, Kind: note.Kind}
		payload.StartedAt = note.StartedAt.UTC().Format(timeFormat)

		if note.CheckName != "" {
			payload.Check = &webhookThing{ID: note.CheckID.String(), Name: note.CheckName}
		} else {
			payload.Server = &webhookThing{ID: note.ServerID.String(), Name: note.ServerName}
		}

		if note.ContainerName != "" {
			payload.Container = &webhookContainer{Name: note.ContainerName}
		}
	}

	if note.ResolvedAt != nil {
		payload.ResolvedAt = note.ResolvedAt.UTC().Format(timeFormat)
	}

	return payload
}

// post sends JSON and expects a 2xx answer. Its errors never hold the
// address: for Slack, Discord and Telegram the address is the secret.
func (s *Service) post(ctx context.Context, address string, body any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encoding notification: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(encoded))
	if err != nil {
		return errors.New("the address cannot be used")
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "Kaze")

	response, err := s.client.Do(request)
	if err != nil {
		if urlError, isURLError := errors.AsType[*url.Error](err); isURLError {
			err = urlError.Err
		}

		return fmt.Errorf("sending failed: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	// Read a little, so the connection can be reused; what it says is not
	// shown, as it may hold anything.
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))

	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("the receiver answered %s", response.Status)
	}

	return nil
}

func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}

	return string(runes[:limit-1]) + "…"
}
