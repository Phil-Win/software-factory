// Package slackbot is the Slack front door: a Socket Mode connection (outbound only) that
// turns mentions, thread replies and button clicks into calls on a Handler, and posts
// messages under each role's name.
package slackbot

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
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

// File is an attachment on a message.
type File struct {
	ID       string
	Name     string
	Mimetype string
	Size     int
	URL      string // url_private_download: needs the bot token and the files:read scope
}

// FilesHandler is a Handler that also takes the files attached to a message. Without it, a
// message's files are dropped and only its text is passed on.
type FilesHandler interface {
	NewRequestFiles(channel, user, ts, text string, files []File)
	ReplyFiles(channel, threadTS, user, ts, text string, files []File)
}

func files(in []slack.File) []File {
	var out []File
	for _, f := range in {
		url := f.URLPrivateDownload
		if url == "" {
			url = f.URLPrivate
		}
		name := f.Name
		if name == "" {
			name = f.Title
		}
		out = append(out, File{ID: f.ID, Name: name, Mimetype: f.Mimetype, Size: f.Size, URL: url})
	}
	return out
}

type Bot struct {
	token  string
	api    *slack.Client
	sm     *socketmode.Client
	selfID string

	mu   sync.Mutex
	seen map[string]bool // event dedupe (Slack retries; a mention arrives as two events)
	ring []string
}

func New(appToken, botToken string) *Bot {
	api := slack.New(botToken, slack.OptionAppLevelToken(appToken))
	return &Bot{token: botToken, api: api, sm: socketmode.New(api), seen: map[string]bool{}}
}

// Download writes an attached file to w, at most max bytes. Without the files:read scope Slack
// answers with its sign-in page rather than an error, so an HTML answer is an error here.
func (b *Bot) Download(ctx context.Context, url string, max int64, w io.Writer) error {
	if !strings.HasPrefix(url, "https://files.slack.com/") {
		return fmt.Errorf("not a Slack file URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("slack answered %s", resp.Status)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return fmt.Errorf("slack answered with a web page, not the file: the app needs the files:read scope")
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, max+1))
	if err == nil && n > max {
		err = fmt.Errorf("file is over %d MB", max>>20)
	}
	return err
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

// CheckBlocks builds a checklist message: each part in its own section, then a Works and a
// Something's wrong button.
func CheckBlocks(parts []string, worksID, wrongID, value string) []slack.Block {
	var out []slack.Block
	for _, p := range parts {
		out = append(out, slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, trimTo(p, 2900), false, false), nil, nil))
	}
	return append(out, slack.NewActionBlock("check",
		slack.NewButtonBlockElement(worksID, value, slack.NewTextBlockObject(slack.PlainTextType, "Works", false, false)).WithStyle(slack.StylePrimary),
		slack.NewButtonBlockElement(wrongID, value, slack.NewTextBlockObject(slack.PlainTextType, "Something's wrong", false, false)),
	))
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
			if fh, ok := h.(FilesHandler); ok {
				fh.NewRequestFiles(ev.Channel, ev.User, ev.TimeStamp, StripMentions(ev.Text), files(ev.Files))
			} else {
				h.NewRequest(ev.Channel, ev.User, ev.TimeStamp, StripMentions(ev.Text))
			}
		}
	case *slackevents.MessageEvent:
		log.Printf("slack: message channel=%s user=%s subtype=%q bot=%t ts=%s thread=%s", ev.Channel, ev.User, ev.SubType, ev.BotID != "", ev.TimeStamp, ev.ThreadTimeStamp)
		// file_share is a message with attachments; other subtypes are edits, joins, bots and the like.
		if (ev.SubType != "" && ev.SubType != "file_share") || ev.BotID != "" || ev.User == "" || ev.User == b.selfID {
			return
		}
		if ev.ThreadTimeStamp != "" && ev.ThreadTimeStamp != ev.TimeStamp && b.once("msg:"+ev.Channel+ev.TimeStamp) {
			var fs []File
			if ev.Message != nil {
				fs = files(ev.Message.Files)
			}
			if fh, ok := h.(FilesHandler); ok {
				fh.ReplyFiles(ev.Channel, ev.ThreadTimeStamp, ev.User, ev.TimeStamp, StripMentions(ev.Text), fs)
			} else {
				h.Reply(ev.Channel, ev.ThreadTimeStamp, ev.User, ev.TimeStamp, StripMentions(ev.Text))
			}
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

// Upload attaches a file to a thread (needs the files:write scope).
func (b *Bot) Upload(ctx context.Context, channel, threadTS, name string, data []byte, comment string) error {
	_, err := b.api.UploadFileContext(ctx, slack.UploadFileParameters{Reader: bytes.NewReader(data), FileSize: len(data),
		Filename: name, Title: name, InitialComment: comment, Channel: channel, ThreadTimestamp: threadTS})
	return err
}
