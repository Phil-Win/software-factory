package factory

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Phil-Win/software-factory/internal/slackbot"
)

// AttachmentsDir is the folder, in a request's working directory, that Phil's attachments are saved to.
const AttachmentsDir = "attachments"

// maxAttachment caps one attached file.
const maxAttachment = 20 << 20

// Downloader fetches an attached Slack file (slackbot.Bot). A Slack without it can't take attachments.
type Downloader interface {
	Download(ctx context.Context, url string, max int64, w io.Writer) error
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// readable reports whether a role can use a file of this type: Claude Code's Read tool opens
// images and PDFs, and text of any kind.
func readable(mimetype, name string) bool {
	m := strings.ToLower(mimetype)
	switch {
	case strings.HasPrefix(m, "image/"), strings.HasPrefix(m, "text/"), m == "application/pdf", m == "application/json":
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".pdf", ".txt", ".md", ".csv", ".json", ".log", ".yaml", ".yml":
		return true
	}
	return false
}

// saveAttachments saves a message's files under the request's attachments folder and returns the
// text to append to Phil's message, telling the role where they are (or why one is missing).
func (c *Coordinator) saveAttachments(ctx context.Context, r *Request, ts string, files []slackbot.File) string {
	if len(files) == 0 {
		return ""
	}
	dl, _ := c.slack.(Downloader)
	dir := filepath.Join(c.WorkDir(r), AttachmentsDir)
	var saved, missed []string
	for i, f := range files {
		name := strings.Trim(unsafeName.ReplaceAllString(f.Name, "_"), "._")
		if name == "" {
			name = fmt.Sprintf("file-%d", i+1)
		}
		label := f.Name
		if label == "" {
			label = name
		}
		rel := filepath.Join(AttachmentsDir, strings.ReplaceAll(ts, ".", "")+"-"+name)
		var err error
		switch {
		case !readable(f.Mimetype, f.Name):
			err = fmt.Errorf("a %s file can't be read here", f.Mimetype)
		case f.Size > maxAttachment:
			err = fmt.Errorf("it's over %d MB", maxAttachment>>20)
		case dl == nil:
			err = fmt.Errorf("this factory can't download files")
		default:
			err = c.download(ctx, dl, f.URL, dir, filepath.Join(c.WorkDir(r), rel))
		}
		if err != nil {
			log.Printf("%s: attachment %q: %v", r.Key(), label, err)
			missed = append(missed, fmt.Sprintf("%s (%v)", label, err))
			if strings.Contains(err.Error(), "files:read") {
				c.slack.Errorf(ctx, c.cfg.LogChannel.ID, "%s: couldn't download Phil's attachment: the Slack app needs the files:read scope (add it under OAuth & Permissions, then reinstall the app)", r.Key())
			}
			continue
		}
		saved = append(saved, rel)
	}
	var b strings.Builder
	if len(saved) > 0 {
		fmt.Fprintf(&b, "\n\nPhil attached, saved in your working directory (open each with the Read tool; it shows images): %s",
			strings.Join(saved, ", "))
	}
	if len(missed) > 0 {
		fmt.Fprintf(&b, "\n\nPhil also attached files the factory couldn't save: %s. If you need what's in them, ask him to paste it as text.",
			strings.Join(missed, "; "))
	}
	return b.String()
}

func (c *Coordinator) download(ctx context.Context, dl Downloader, url, dir, path string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := dl.Download(ctx, url, maxAttachment, tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// attachmentList names the request's saved attachments, for a fresh session's catch-up.
func (c *Coordinator) attachmentList(r *Request) string {
	entries, err := os.ReadDir(filepath.Join(c.WorkDir(r), AttachmentsDir))
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, filepath.Join(AttachmentsDir, e.Name()))
		}
	}
	return strings.Join(names, ", ")
}
