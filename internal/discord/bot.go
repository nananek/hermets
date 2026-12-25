package discord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"

	"github.com/nananek/hermets/internal/auth"
)

type Config struct {
	Token          string
	Endpoint       string
	APIVersion     string
	ChannelID      string
	AllowedUserIDs []string
}

// ConfigureEndpoint points discordgo at a Discord-compatible server and API
// version. An empty endpoint uses the official discord.com host.
func ConfigureEndpoint(base, apiVersion string) error {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "https://discord.com/"
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid discord endpoint %q", base)
	}
	apiVersion = strings.TrimSpace(apiVersion)
	if apiVersion == "" {
		apiVersion = "9"
	}
	if !regexp.MustCompile(`^[0-9]+$`).MatchString(apiVersion) {
		return fmt.Errorf("invalid discord API version %q", apiVersion)
	}
	discordgo.APIVersion = apiVersion
	base = strings.TrimRight(base, "/") + "/"
	discordgo.EndpointDiscord = base
	discordgo.EndpointAPI = base + "api/v" + discordgo.APIVersion + "/"
	discordgo.EndpointGuilds = discordgo.EndpointAPI + "guilds/"
	discordgo.EndpointChannels = discordgo.EndpointAPI + "channels/"
	discordgo.EndpointUsers = discordgo.EndpointAPI + "users/"
	discordgo.EndpointGateway = discordgo.EndpointAPI + "gateway"
	discordgo.EndpointGatewayBot = discordgo.EndpointGateway + "/bot"
	discordgo.EndpointWebhooks = discordgo.EndpointAPI + "webhooks/"
	discordgo.EndpointStickers = discordgo.EndpointAPI + "stickers/"
	discordgo.EndpointStageInstances = discordgo.EndpointAPI + "stage-instances"
	discordgo.EndpointSKUs = discordgo.EndpointAPI + "skus"
	discordgo.EndpointVoice = discordgo.EndpointAPI + "/voice/"
	discordgo.EndpointVoiceRegions = discordgo.EndpointVoice + "regions"
	discordgo.EndpointGuildCreate = discordgo.EndpointAPI + "guilds"
	discordgo.EndpointApplications = discordgo.EndpointAPI + "applications"
	discordgo.EndpointOAuth2 = discordgo.EndpointAPI + "oauth2/"
	discordgo.EndpointOAuth2Applications = discordgo.EndpointOAuth2 + "applications"
	return nil
}

type Decider interface {
	Decide(id, actorID string, approved, persistent bool) (auth.Decision, error)
	DecideConfirmed(id, actorID string, approved, persistent bool) (auth.Decision, error)
	Question(id, actorID, question string) (auth.Decision, error)
}

type Bot struct {
	session   *discordgo.Session
	channelID string
	allowed   map[string]struct{}
	logger    *slog.Logger

	mu      sync.RWMutex
	decider Decider
	close   sync.Once
}

func NewBot(cfg Config, logger *slog.Logger) (*Bot, error) {
	if cfg.Token == "" {
		return nil, errors.New("discord bot token is required")
	}
	if cfg.ChannelID == "" {
		return nil, errors.New("discord channel ID is required")
	}
	if len(cfg.AllowedUserIDs) == 0 {
		return nil, errors.New("at least one Discord approver ID is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if err := ConfigureEndpoint(cfg.Endpoint, cfg.APIVersion); err != nil {
		return nil, err
	}
	session, err := discordgo.New("Bot " + cfg.Token)
	if err != nil {
		return nil, err
	}
	session.Identify.Intents = discordgo.IntentGuilds | discordgo.IntentDirectMessages
	allowed := make(map[string]struct{}, len(cfg.AllowedUserIDs))
	for _, id := range cfg.AllowedUserIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, errors.New("empty Discord approver ID")
		}
		allowed[id] = struct{}{}
	}
	b := &Bot{
		session:   session,
		channelID: cfg.ChannelID,
		allowed:   allowed,
		logger:    logger,
	}
	session.AddHandler(b.handleInteraction)
	return b, nil
}

func (b *Bot) SetDecider(d Decider) {
	b.mu.Lock()
	b.decider = d
	b.mu.Unlock()
}

func (b *Bot) Start(ctx context.Context) error {
	if err := b.session.Open(); err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = b.Close()
	}()
	return nil
}

func (b *Bot) Close() error {
	var err error
	b.close.Do(func() {
		err = b.session.Close()
	})
	return err
}

func (b *Bot) Publish(_ context.Context, req auth.Request) (auth.MessageRef, error) {
	msg, err := b.session.ChannelMessageSendComplex(b.channelID, &discordgo.MessageSend{
		Embeds:     []*discordgo.MessageEmbed{requestEmbed(req)},
		Components: requestComponents(req),
	})
	if err != nil {
		return auth.MessageRef{}, err
	}
	return auth.MessageRef{ChannelID: msg.ChannelID, MessageID: msg.ID}, nil
}

func (b *Bot) Resolve(_ context.Context, ref auth.MessageRef, dec auth.Decision) error {
	embed := decisionEmbed(dec)
	components := []discordgo.MessageComponent{}
	_, err := b.session.ChannelMessageEditComplex(&discordgo.MessageEdit{
		Channel:    ref.ChannelID,
		ID:         ref.MessageID,
		Embeds:     &[]*discordgo.MessageEmbed{embed},
		Components: &components,
	})
	return err
}

func (b *Bot) handleInteraction(s *discordgo.Session, i *discordgo.InteractionCreate) {
	switch i.Type {
	case discordgo.InteractionMessageComponent:
		b.handleComponent(s, i)
	case discordgo.InteractionModalSubmit:
		b.handleModalSubmit(s, i)
	}
}

func (b *Bot) handleComponent(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.MessageComponentData()
	action, reqID, ok := parseCustomID(data.CustomID)
	if !ok {
		return
	}
	actorID, ok := b.allowedActor(s, i)
	if !ok {
		return
	}
	decider := b.currentDecider()
	if decider == nil {
		b.respondError(s, i, "approval backend is not ready")
		return
	}
	if action == "question" {
		if err := s.InteractionRespond(i.Interaction, questionModal(reqID)); err != nil {
			b.logger.Warn("discord modal response failed", "request_id", reqID, "error", err)
		}
		return
	}
	if action == "persist" {
		if err := s.InteractionRespond(i.Interaction, persistentConfirmModal(reqID)); err != nil {
			b.logger.Warn("discord modal response failed", "request_id", reqID, "error", err)
		}
		return
	}
	dec, err := decider.Decide(reqID, actorID, action == "approve", false)
	if err != nil {
		b.logger.Warn("discord decision rejected", "request_id", reqID, "actor", actorID, "error", err)
		b.respondError(s, i, "request could not be decided: "+err.Error())
		return
	}
	b.respondDecision(s, i, reqID, dec)
}

func (b *Bot) handleModalSubmit(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ModalSubmitData()
	action, reqID, ok := parseCustomID(data.CustomID)
	if !ok || (action != "question" && action != "persist") {
		return
	}
	actorID, ok := b.allowedActor(s, i)
	if !ok {
		return
	}
	decider := b.currentDecider()
	if decider == nil {
		b.respondError(s, i, "approval backend is not ready")
		return
	}
	if action == "persist" {
		confirm, _ := findTextInput(data.Components, persistentConfirmInputID)
		if strings.TrimSpace(confirm) != persistentConfirmWord {
			b.respondError(s, i, "Type "+persistentConfirmWord+" to confirm persistent approval")
			return
		}
		dec, err := decider.DecideConfirmed(reqID, actorID, true, true)
		if err != nil {
			b.logger.Warn("discord persistent decision rejected", "request_id", reqID, "actor", actorID, "error", err)
			b.respondError(s, i, "request could not be decided: "+err.Error())
			return
		}
		b.respondDecision(s, i, reqID, dec)
		return
	}
	question, _ := findTextInput(data.Components, questionInputID)
	if strings.TrimSpace(question) == "" {
		b.respondError(s, i, "question is required")
		return
	}
	dec, err := decider.Question(reqID, actorID, question)
	if err != nil {
		b.logger.Warn("discord question rejected", "request_id", reqID, "actor", actorID, "error", err)
		b.respondError(s, i, "question could not be returned: "+err.Error())
		return
	}
	b.respondDecision(s, i, reqID, dec)
}

func (b *Bot) respondDecision(s *discordgo.Session, i *discordgo.InteractionCreate, reqID string, dec auth.Decision) {
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseUpdateMessage,
		Data: &discordgo.InteractionResponseData{
			Embeds:     []*discordgo.MessageEmbed{decisionEmbed(dec)},
			Components: []discordgo.MessageComponent{},
		},
	}); err != nil {
		b.logger.Warn("discord interaction response failed", "request_id", reqID, "error", err)
	}
}

func (b *Bot) allowedActor(s *discordgo.Session, i *discordgo.InteractionCreate) (string, bool) {
	actorID := interactionUserID(i)
	if _, allowed := b.allowed[actorID]; allowed {
		return actorID, true
	}
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: "You are not authorized to approve hermets requests.",
			Flags:   discordgo.MessageFlagsEphemeral,
		},
	})
	return "", false
}

func (b *Bot) currentDecider() Decider {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.decider
}

func (b *Bot) respondError(s *discordgo.Session, i *discordgo.InteractionCreate, message string) {
	_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: message,
			Flags:   discordgo.MessageFlagsEphemeral,
		},
	})
}

func interactionUserID(i *discordgo.InteractionCreate) string {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User.ID
	}
	if i.User != nil {
		return i.User.ID
	}
	return ""
}

func parseCustomID(id string) (action, requestID string, ok bool) {
	parts := strings.Split(id, ":")
	if len(parts) != 3 || parts[0] != "hermets" || parts[2] == "" {
		return "", "", false
	}
	switch parts[1] {
	case "approve", "persist", "question", "deny":
		return parts[1], parts[2], true
	default:
		return "", "", false
	}
}

const (
	questionInputID          = "question"
	persistentConfirmInputID = "confirm"
	persistentConfirmWord    = "PERSIST"
)

func requestComponents(req auth.Request) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{
				Label:    "Approve",
				Style:    discordgo.SuccessButton,
				CustomID: fmt.Sprintf("hermets:approve:%s", req.ID),
			},
			discordgo.Button{
				Label:    "Approve persistently",
				Style:    discordgo.PrimaryButton,
				CustomID: fmt.Sprintf("hermets:persist:%s", req.ID),
			},
			discordgo.Button{
				Label:    "Ask question",
				Style:    discordgo.SecondaryButton,
				CustomID: fmt.Sprintf("hermets:question:%s", req.ID),
			},
			discordgo.Button{
				Label:    "Deny",
				Style:    discordgo.DangerButton,
				CustomID: fmt.Sprintf("hermets:deny:%s", req.ID),
			},
		}},
	}
}

func questionModal(reqID string) *discordgo.InteractionResponse {
	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: fmt.Sprintf("hermets:question:%s", reqID),
			Title:    "Ask a question",
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    questionInputID,
						Label:       "Question for the requester",
						Style:       discordgo.TextInputParagraph,
						Placeholder: "What should Hermes clarify or change before re-requesting?",
						Required:    true,
						MaxLength:   auth.MaxQuestionLength,
					},
				}},
			},
		},
	}
}

func persistentConfirmModal(reqID string) *discordgo.InteractionResponse {
	return &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseModal,
		Data: &discordgo.InteractionResponseData{
			CustomID: fmt.Sprintf("hermets:persist:%s", reqID),
			Title:    "Confirm persistent approval",
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{
						CustomID:    persistentConfirmInputID,
						Label:       "Type PERSIST to approve without expiry",
						Style:       discordgo.TextInputShort,
						Placeholder: persistentConfirmWord,
						Required:    true,
						MinLength:   len(persistentConfirmWord),
						MaxLength:   len(persistentConfirmWord),
					},
				}},
			},
		},
	}
}

func findTextInput(components []discordgo.MessageComponent, customID string) (string, bool) {
	for _, component := range components {
		switch c := component.(type) {
		case *discordgo.ActionsRow:
			if v, ok := findTextInput(c.Components, customID); ok {
				return v, true
			}
		case discordgo.ActionsRow:
			if v, ok := findTextInput(c.Components, customID); ok {
				return v, true
			}
		case *discordgo.TextInput:
			if c.CustomID == customID {
				return c.Value, true
			}
		case discordgo.TextInput:
			if c.CustomID == customID {
				return c.Value, true
			}
		}
	}
	return "", false
}

func requestEmbed(req auth.Request) *discordgo.MessageEmbed {
	ttl := req.TTL.String()
	if req.Persistent {
		ttl += " (persistent requested)"
	}
	return &discordgo.MessageEmbed{
		Title:       "Hermes network access request",
		Description: truncate(req.Reason, 1800),
		Color:       0x2b6cb0,
		Fields: []*discordgo.MessageEmbedField{
			{Name: "Request ID", Value: req.ID, Inline: true},
			{Name: "Requested TTL", Value: ttl, Inline: true},
			{Name: "Domains", Value: truncate(strings.Join(req.Domains, "\n"), 1024)},
			{Name: "Session", Value: truncate(nonEmpty(req.SessionID, "unknown"), 1024), Inline: true},
		},
		Footer: &discordgo.MessageEmbedFooter{Text: "hermets-gatekeeper"},
	}
}

func decisionEmbed(dec auth.Decision) *discordgo.MessageEmbed {
	title := "Hermes network access request: denied"
	color := 0xc53030
	decision := nonEmpty(dec.Reason, map[bool]string{true: "approved", false: "denied"}[dec.Approved])
	if dec.Question != "" {
		title = "Hermes network access request: question returned"
		color = 0xdd6b20
		decision = "question"
	} else if dec.Approved {
		title = "Hermes network access request: approved"
		color = 0x2f855a
		if dec.Persistent {
			title = "Hermes network access request: approved persistently"
		}
	}
	ttl := "n/a"
	if dec.Approved {
		if dec.Persistent {
			ttl = "persistent"
		} else {
			ttl = dec.TTL.String()
		}
	}
	fields := []*discordgo.MessageEmbedField{
		{Name: "Request ID", Value: dec.RequestID, Inline: true},
		{Name: "Decision", Value: decision, Inline: true},
		{Name: "TTL", Value: ttl, Inline: true},
		{Name: "Domains", Value: truncate(strings.Join(dec.Request.Domains, "\n"), 1024)},
	}
	if dec.Question != "" {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "Question", Value: truncate(dec.Question, 1024)})
	}
	if dec.ApproverID != "" {
		fields = append(fields, &discordgo.MessageEmbedField{Name: "Approver", Value: "<@" + dec.ApproverID + ">", Inline: true})
	}
	return &discordgo.MessageEmbed{
		Title:       title,
		Description: truncate(dec.Request.Reason, 1800),
		Color:       color,
		Fields:      fields,
		Timestamp:   dec.DecidedAt.UTC().Format(time.RFC3339),
		Footer:      &discordgo.MessageEmbedFooter{Text: "hermets-gatekeeper"},
	}
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
