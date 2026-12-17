// Package slackbot is the Slack front door: a Socket Mode connection (outbound only) that
// turns mentions, thread replies and button clicks into calls on a Handler, and posts
// messages under each role's name.
package slackbot

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

// Handler receives Slack input. Calls come from the Socket Mode loop and must not block.
type Handler interface {
	// NewRequest: a top-level message that mentions the bot.
	NewRequest(channel, user, ts, text string)
	// Reply: a message in a thread (not from a bot).
	Reply(channel, threadTS, user, ts, text string)
	// Action: a button click. value is what the button carried.
	Action(actionID, value, user, channel, threadTS string)
}

type Bot struct {
	api    *slack.Client
	sm     *socketmode.Client
	selfID string

	mu   sync.Mutex
	seen map[string]bool // event dedupe (Slack retries; a mention arrives as two events)
	ring []string
}

func New(appToken, botToken string) *Bot {
	api := slack.New(botToken, slack.OptionAppLevelToken(appToken))
	return &Bot{api: api, sm: socketmode.New(api), seen: map[string]bool{}}
}

// Auth checks the bot token and records the bot's own user ID.
func (b *Bot) Auth(ctx context.Context) (team string, err error) {
	r, err := b.api.AuthTestContext(ctx)
	if err != nil {
		return "", err
	}
	b.selfID = r.UserID
	return r.Team, nil
}

// ChannelName returns a channel's name, for checking the config at startup.
func (b *Bot) ChannelName(ctx context.Context, id string) (string, error) {
	c, err := b.api.GetConversationInfoContext(ctx, &slack.GetConversationInfoInput{ChannelID: id})
	if err != nil {
		return "", err
	}
	return c.Name, nil
}

// Message is what a role posts.
type Message struct {
	Channel  string
	ThreadTS string
	As       string // role display name, e.g. "CM Business Analyst"; "" = the app's own name
	Icon     string // emoji override; "" = the app's icon
	Text     string
	Blocks   []slack.Block
}

// Post sends a message and returns its ts.
func (b *Bot) Post(ctx context.Context, m Message) (string, error) {
	opts := []slack.MsgOption{slack.MsgOptionText(Trim(m.Text), false)}
	if m.ThreadTS != "" {
		opts = append(opts, slack.MsgOptionTS(m.ThreadTS))
	}
	if m.As != "" {
		opts = append(opts, slack.MsgOptionUsername(m.As))
	}
	if m.Icon != "" {
		opts = append(opts, slack.MsgOptionIconEmoji(m.Icon))
	}
	if len(m.Blocks) > 0 {
		opts = append(opts, slack.MsgOptionBlocks(m.Blocks...))
	}
	_, ts, err := b.api.PostMessageContext(ctx, m.Channel, opts...)
	return ts, err
}

func (b *Bot) React(ctx context.Context, channel, ts, emoji string) {
	_ = b.api.AddReactionContext(ctx, emoji, slack.ItemRef{Channel: channel, Timestamp: ts})
}

// Permalink returns a link to a message, or "".
func (b *Bot) Permalink(ctx context.Context, channel, ts string) string {
	u, _ := b.api.GetPermalinkContext(ctx, &slack.PermalinkParameters{Channel: channel, Ts: ts})
	return u
}

// Trim keeps a message under Slack's practical limit; long documents go to the issue.
func Trim(s string) string { return trimTo(s, 3500) }

func trimTo(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n…(truncated; full text on the issue)"
}

// GateBlocks builds a message with Approve / Request changes buttons.
func GateBlocks(text, approveID, changesID, value string) []slack.Block {
	return []slack.Block{
		// Section text is capped at 3000 characters.
		slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, trimTo(text, 2900), false, false), nil, nil),
		slack.NewActionBlock("gate",
			slack.NewButtonBlockElement(approveID, value, slack.NewTextBlockObject(slack.PlainTextType, "Approve", false, false)).WithStyle(slack.StylePrimary),
			slack.NewButtonBlockElement(changesID, value, slack.NewTextBlockObject(slack.PlainTextType, "Request changes", false, false)),
		),
	}
}

func (b *Bot) once(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen[key] {
		return false
	}
	b.seen[key] = true
	b.ring = append(b.ring, key)
	if len(b.ring) > 2000 {
		delete(b.seen, b.ring[0])
		b.ring = b.ring[1:]
	}
	return true
}

var mention = regexp.MustCompile(`<@[A-Z0-9]+>`)

// StripMentions removes <@U…> mentions and trims.
func StripMentions(s string) string { return strings.TrimSpace(mention.ReplaceAllString(s, "")) }

// Run handles Socket Mode events until ctx ends.
func (b *Bot) Run(ctx context.Context, h Handler) error {
	go func() {
		for ev := range b.sm.Events {
			switch ev.Type {
			case socketmode.EventTypeConnected:
				log.Printf("slack: connected")
			case socketmode.EventTypeConnectionError:
				log.Printf("slack: connection error: %v", ev.Data)
			case socketmode.EventTypeEventsAPI:
				b.sm.Ack(*ev.Request)
				if e, ok := ev.Data.(slackevents.EventsAPIEvent); ok {
					b.dispatch(e, h)
				} else {
					log.Printf("slack: events_api with unexpected data %T", ev.Data)
				}
			case socketmode.EventTypeHello, socketmode.EventTypeConnecting:
			case socketmode.EventTypeInteractive:
				b.sm.Ack(*ev.Request)
				if cb, ok := ev.Data.(slack.InteractionCallback); ok && cb.Type == slack.InteractionTypeBlockActions {
					for _, a := range cb.ActionCallback.BlockActions {
						if b.once("act:" + cb.Container.MessageTs + a.ActionID + a.ActionTs) {
							thread := cb.Container.ThreadTs
							if thread == "" {
								thread = cb.Message.ThreadTimestamp
							}
							h.Action(a.ActionID, a.Value, cb.User.ID, cb.Channel.ID, thread)
						}
					}
				}
			}
		}
	}()
	return b.sm.RunContext(ctx)
}

func (b *Bot) dispatch(e slackevents.EventsAPIEvent, h Handler) {
	if e.Type != slackevents.CallbackEvent {
		log.Printf("slack: ignoring outer event %s", e.Type)
		return
	}
	switch ev := e.InnerEvent.Data.(type) {
	case *slackevents.AppMentionEvent:
		log.Printf("slack: app_mention channel=%s user=%s ts=%s thread=%s", ev.Channel, ev.User, ev.TimeStamp, ev.ThreadTimeStamp)
		// Thread mentions also arrive as message events; handle those there.
		if ev.ThreadTimeStamp == "" && ev.User != b.selfID && b.once("msg:"+ev.Channel+ev.TimeStamp) {
			h.NewRequest(ev.Channel, ev.User, ev.TimeStamp, StripMentions(ev.Text))
		}
	case *slackevents.MessageEvent:
		log.Printf("slack: message channel=%s user=%s subtype=%q bot=%t ts=%s thread=%s", ev.Channel, ev.User, ev.SubType, ev.BotID != "", ev.TimeStamp, ev.ThreadTimeStamp)
		if ev.SubType != "" || ev.BotID != "" || ev.User == "" || ev.User == b.selfID {
			return
		}
		if ev.ThreadTimeStamp != "" && ev.ThreadTimeStamp != ev.TimeStamp && b.once("msg:"+ev.Channel+ev.TimeStamp) {
			h.Reply(ev.Channel, ev.ThreadTimeStamp, ev.User, ev.TimeStamp, StripMentions(ev.Text))
		}
	default:
		log.Printf("slack: unhandled event %s (%T)", e.InnerEvent.Type, e.InnerEvent.Data)
	}
}

// Errorf posts to the log channel and the process log.
func (b *Bot) Errorf(ctx context.Context, channel, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Print(msg)
	if channel != "" {
		_, _ = b.Post(ctx, Message{Channel: channel, Text: ":rotating_light: " + msg})
	}
}
