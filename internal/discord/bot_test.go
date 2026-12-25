package discord

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bwmarrin/discordgo"

	"github.com/nananek/hermets/internal/auth"
)

type fakeDecider struct {
	mu        sync.Mutex
	decisions []string
	confirmed []string
	questions []string
	qErr      error
}

func (f *fakeDecider) Decide(id, actorID string, approved, persistent bool) (auth.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decisions = append(f.decisions, actorID+":"+id)
	return auth.Decision{RequestID: id, Approved: approved, Persistent: approved && persistent, ApproverID: actorID}, nil
}

func (f *fakeDecider) DecideConfirmed(id, actorID string, approved, persistent bool) (auth.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirmed = append(f.confirmed, actorID+":"+id)
	return auth.Decision{RequestID: id, Approved: approved, Persistent: approved && persistent, ApproverID: actorID}, nil
}

func (f *fakeDecider) Question(id, actorID, question string) (auth.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.qErr != nil {
		return auth.Decision{}, f.qErr
	}
	f.questions = append(f.questions, actorID+":"+id+":"+question)
	return auth.Decision{RequestID: id, Question: question, ApproverID: actorID}, nil
}

func TestRequestComponentsAlwaysIncludePersistAndQuestion(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		components := requestComponents(auth.Request{ID: "req-1", Persistent: persistent})
		if len(components) != 1 {
			t.Fatalf("got %d component rows, want 1", len(components))
		}
		row, ok := components[0].(discordgo.ActionsRow)
		if !ok {
			t.Fatalf("unexpected component type %T", components[0])
		}
		ids := map[string]bool{}
		for _, c := range row.Components {
			button, ok := c.(discordgo.Button)
			if !ok {
				t.Fatalf("unexpected button type %T", c)
			}
			ids[button.CustomID] = true
		}
		for _, want := range []string{
			"hermets:approve:req-1",
			"hermets:persist:req-1",
			"hermets:question:req-1",
			"hermets:deny:req-1",
		} {
			if !ids[want] {
				t.Errorf("persistent=%v: missing button %q", persistent, want)
			}
		}
	}
}

func TestQuestionModalAndEmbed(t *testing.T) {
	resp := questionModal("req-1")
	if resp.Type != discordgo.InteractionResponseModal {
		t.Fatalf("response type = %v, want modal", resp.Type)
	}
	if resp.Data.CustomID != "hermets:question:req-1" {
		t.Fatalf("modal custom ID = %q", resp.Data.CustomID)
	}
	row, ok := resp.Data.Components[0].(discordgo.ActionsRow)
	if !ok || len(row.Components) != 1 {
		t.Fatalf("unexpected modal components: %#v", resp.Data.Components)
	}
	input, ok := row.Components[0].(discordgo.TextInput)
	if !ok || input.CustomID != questionInputID || !input.Required || input.MaxLength != auth.MaxQuestionLength {
		t.Fatalf("unexpected text input: %#v", row.Components[0])
	}

	embed := decisionEmbed(auth.Decision{
		RequestID:  "req-1",
		Request:    auth.Request{Domains: []string{"api.example.com"}, Reason: "need API"},
		Question:   "Which endpoint?",
		ApproverID: "user-1",
	})
	if embed.Title != "Hermes network access request: question returned" {
		t.Fatalf("unexpected title: %q", embed.Title)
	}
	found := false
	for _, field := range embed.Fields {
		if field.Name == "Question" && field.Value == "Which endpoint?" {
			found = true
		}
	}
	if !found {
		t.Fatalf("question field missing: %+v", embed.Fields)
	}
}

func TestFindTextInput(t *testing.T) {
	components := []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.TextInput{CustomID: "other", Value: "x"},
			discordgo.TextInput{CustomID: questionInputID, Value: "  what?  "},
		}},
	}
	got, ok := findTextInput(components, questionInputID)
	if !ok || got != "  what?  " {
		t.Fatalf("findTextInput = (%q, %v)", got, ok)
	}
	if _, ok := findTextInput(components, "missing"); ok {
		t.Fatal("missing input should not be found")
	}
}

func newInteractionBot(t *testing.T, d Decider) (*Bot, *discordgo.Session, *[]map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var responses []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("invalid interaction payload: %v", err)
		}
		mu.Lock()
		responses = append(responses, payload)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	if err := ConfigureEndpoint(server.URL, "9"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ConfigureEndpoint("https://discord.com/", "9") })
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	bot := &Bot{
		allowed: map[string]struct{}{"user-1": {}},
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	bot.SetDecider(d)
	return bot, session, &responses
}

func componentInteraction(customID, actorID string) *discordgo.InteractionCreate {
	return &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID:    "inter-1",
		Token: "token-1",
		Type:  discordgo.InteractionMessageComponent,
		Data:  discordgo.MessageComponentInteractionData{CustomID: customID},
		Member: &discordgo.Member{
			User: &discordgo.User{ID: actorID},
		},
	}}
}

func modalInteraction(customID, actorID, question string) *discordgo.InteractionCreate {
	return modalInteractionWithInput(customID, actorID, questionInputID, question)
}

func modalInteractionWithInput(customID, actorID, inputID, value string) *discordgo.InteractionCreate {
	return &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID:    "inter-2",
		Token: "token-2",
		Type:  discordgo.InteractionModalSubmit,
		Data: discordgo.ModalSubmitInteractionData{
			CustomID: customID,
			Components: []discordgo.MessageComponent{
				discordgo.ActionsRow{Components: []discordgo.MessageComponent{
					discordgo.TextInput{CustomID: inputID, Value: value},
				}},
			},
		},
		Member: &discordgo.Member{
			User: &discordgo.User{ID: actorID},
		},
	}}
}

func TestHandleQuestionComponentOpensModal(t *testing.T) {
	d := &fakeDecider{}
	bot, session, responses := newInteractionBot(t, d)
	bot.handleInteraction(session, componentInteraction("hermets:question:req-1", "user-1"))
	if len(*responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(*responses))
	}
	payload := (*responses)[0]
	if payload["type"] != float64(discordgo.InteractionResponseModal) {
		t.Fatalf("unexpected response: %#v", payload)
	}
	data, _ := payload["data"].(map[string]any)
	if data["custom_id"] != "hermets:question:req-1" {
		t.Fatalf("unexpected modal data: %#v", data)
	}
	if len(d.questions) != 0 {
		t.Fatal("opening the modal must not close the request")
	}
}

func TestHandleQuestionModalSubmit(t *testing.T) {
	d := &fakeDecider{}
	bot, session, responses := newInteractionBot(t, d)
	bot.handleInteraction(session, modalInteraction("hermets:question:req-1", "user-1", "Which endpoint?"))
	if len(d.questions) != 1 || d.questions[0] != "user-1:req-1:Which endpoint?" {
		t.Fatalf("unexpected question calls: %+v", d.questions)
	}
	if len(*responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(*responses))
	}
	payload := (*responses)[0]
	if payload["type"] != float64(discordgo.InteractionResponseUpdateMessage) {
		t.Fatalf("unexpected response: %#v", payload)
	}
	body, _ := json.Marshal(payload)
	if !strings.Contains(string(body), "question returned") || !strings.Contains(string(body), "Which endpoint?") {
		t.Fatalf("question not shown in updated message: %s", body)
	}
}

func TestHandleQuestionRejectsUnauthorizedAndEmpty(t *testing.T) {
	d := &fakeDecider{}
	bot, session, responses := newInteractionBot(t, d)
	bot.handleInteraction(session, modalInteraction("hermets:question:req-1", "intruder", "Why?"))
	if len(d.questions) != 0 {
		t.Fatalf("unauthorized user returned question: %+v", d.questions)
	}
	bot.handleInteraction(session, modalInteraction("hermets:question:req-1", "user-1", "   "))
	if len(d.questions) != 0 {
		t.Fatalf("empty question should not be sent: %+v", d.questions)
	}
	if len(*responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(*responses))
	}
	for _, payload := range *responses {
		if payload["type"] != float64(discordgo.InteractionResponseChannelMessageWithSource) {
			t.Fatalf("expected ephemeral error, got %#v", payload)
		}
	}
}

func TestHandleQuestionModalSubmitBackendError(t *testing.T) {
	d := &fakeDecider{qErr: auth.ErrNotFound}
	bot, session, responses := newInteractionBot(t, d)
	bot.handleInteraction(session, modalInteraction("hermets:question:req-1", "user-1", "Why?"))
	if len(*responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(*responses))
	}
	payload := (*responses)[0]
	if payload["type"] != float64(discordgo.InteractionResponseChannelMessageWithSource) {
		t.Fatalf("expected ephemeral error, got %#v", payload)
	}
}

func TestHandlePersistComponentRequiresConfirmationModal(t *testing.T) {
	d := &fakeDecider{}
	bot, session, responses := newInteractionBot(t, d)
	bot.handleInteraction(session, componentInteraction("hermets:persist:req-1", "user-1"))
	if len(d.decisions) != 0 || len(d.confirmed) != 0 {
		t.Fatalf("persist click must not decide directly: decisions=%+v confirmed=%+v", d.decisions, d.confirmed)
	}
	if len(*responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(*responses))
	}
	payload := (*responses)[0]
	if payload["type"] != float64(discordgo.InteractionResponseModal) {
		t.Fatalf("unexpected response: %#v", payload)
	}
	data, _ := payload["data"].(map[string]any)
	if data["custom_id"] != "hermets:persist:req-1" {
		t.Fatalf("unexpected modal data: %#v", data)
	}
}

func TestHandlePersistConfirmModalSubmit(t *testing.T) {
	d := &fakeDecider{}
	bot, session, responses := newInteractionBot(t, d)
	bot.handleInteraction(session, modalInteractionWithInput("hermets:persist:req-1", "user-1", persistentConfirmInputID, "PERSIST"))
	if len(d.confirmed) != 1 || d.confirmed[0] != "user-1:req-1" {
		t.Fatalf("unexpected confirmed calls: %+v", d.confirmed)
	}
	if len(d.decisions) != 0 {
		t.Fatalf("unconfirmed Decide should not be called: %+v", d.decisions)
	}
	if len(*responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(*responses))
	}
	payload := (*responses)[0]
	if payload["type"] != float64(discordgo.InteractionResponseUpdateMessage) {
		t.Fatalf("unexpected response: %#v", payload)
	}
}

func TestHandlePersistConfirmModalRejectsWrongWord(t *testing.T) {
	d := &fakeDecider{}
	bot, session, responses := newInteractionBot(t, d)
	bot.handleInteraction(session, modalInteractionWithInput("hermets:persist:req-1", "user-1", persistentConfirmInputID, "yes"))
	if len(d.confirmed) != 0 {
		t.Fatalf("wrong confirmation word should not call DecideConfirmed: %+v", d.confirmed)
	}
	if len(*responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(*responses))
	}
	payload := (*responses)[0]
	if payload["type"] != float64(discordgo.InteractionResponseChannelMessageWithSource) {
		t.Fatalf("expected ephemeral error, got %#v", payload)
	}
}
