package factory

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Phil-Win/software-factory/internal/claude"
	"github.com/Phil-Win/software-factory/internal/gh"
)

// The hq repo's vision/ files reach every role's system prompt, in name order.
func TestVisionInSystemPrompt(t *testing.T) {
	var mu sync.Mutex
	var system string
	e := newFlow(t, nil, func(o claude.Opts) (*claude.Result, error) {
		mu.Lock()
		system = o.SystemPrompt
		mu.Unlock()
		return quietRun(o)
	})
	bin := filepath.Dir(e.ghLog)
	os.WriteFile(filepath.Join(bin, "vision.json"), []byte(`[
		{"name":"tracker.md","path":"vision/tracker.md","type":"file"},
		{"name":"README.md","path":"vision/README.md","type":"file"},
		{"name":"img","path":"vision/img","type":"dir"},
		{"name":"logo.png","path":"vision/logo.png","type":"file"}]`), 0o644)
	os.WriteFile(filepath.Join(bin, "vision-README.md"), []byte("Grade cards for profit, never sell at a loss."), 0o644)
	os.WriteFile(filepath.Join(bin, "vision-tracker.md"), []byte("The tracker owns all market data."), 0o644)
	e.start()
	e.c.NewRequest("C1", "U1", "100.1", "Add an export")
	e.waitPost("analyst", inThread("100.1", "Which one?"))
	mu.Lock()
	defer mu.Unlock()
	i, j := strings.Index(system, "never sell at a loss"), strings.Index(system, "owns all market data")
	if !strings.Contains(system, "# Phil's vision") || i < 0 || j < 0 || i > j {
		t.Fatalf("system prompt:\n%s", system)
	}
	if strings.Contains(system, "logo.png") {
		t.Error("non-Markdown file included")
	}
}

// No vision dir: no section.
func TestNoVision(t *testing.T) {
	if s := visionText("o/app1", nil); s != "" {
		t.Errorf("got %q", s)
	}
	long := visionText("o/app1", []gh.DocFile{{Name: "a.md", Text: strings.Repeat("x", visionCap+10)}})
	if len(long) > visionCap+200 || !strings.Contains(long, "was cut") {
		t.Errorf("not capped: %d", len(long))
	}
}
