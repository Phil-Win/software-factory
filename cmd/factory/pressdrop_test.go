package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// One check page, R9, R11: `factory press-drop -config <file> <id>` writes one press file from stdin into the intake
// folder and nothing else. It is run as the built binary, as the collector's host would run it. Made-up data only.

const dropConfig = "suite: x\nowners: [U1]\nlog_channel: {id: C1}\ndata_dir: %s\nrepos_dir: /r\napps:\n" +
	"- key: shop\n  name: Shop\n  enabled: true\n  channel: {id: C2}\n  issue_repo: o/api\n  repos:\n  - name: api\n    upstream: o/api\n    fork: f/api\n"

const dropID = "0123456789abcdef0123456789abcdef"

func buildFactory(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("press-drop refuses to run as root")
	}
	bin := filepath.Join(t.TempDir(), "factory")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

type dropEnv struct {
	bin, cfg, data string
}

func newDrop(t *testing.T) dropEnv {
	t.Helper()
	bin := buildFactory(t)
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "s.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(dropConfig, data)), 0o644); err != nil {
		t.Fatal(err)
	}
	return dropEnv{bin, cfg, data}
}

func (d dropEnv) run(id, stdin string) (string, error) {
	cmd := exec.Command(d.bin, "press-drop", "-config", d.cfg, id)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func (d dropEnv) file(id string) string {
	return filepath.Join(d.data, "state", "presses", "in", id+".json")
}

func (d dropEnv) written() []string {
	var got []string
	filepath.Walk(filepath.Join(d.data, "state", "presses"), func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			got = append(got, p)
		}
		return nil
	})
	return got
}

func pressJSON(id string, pad int) string {
	return fmt.Sprintf(`{"v":1,"id":%q,"key":"o/api#1","kind":"wrong","text":"SECRET-WORDS","account":"a@example.com","at":"2026-12-27T10:00:00Z","pad":%q}`, id, strings.Repeat("p", pad))
}

func TestPressDropWritesTheFileAndPrintsNothing(t *testing.T) {
	d := newDrop(t)
	in := pressJSON(dropID, 0)
	out, err := d.run(dropID, in)
	if err != nil || out != "" {
		t.Fatalf("err %v, output %q", err, out)
	}
	b, err := os.ReadFile(d.file(dropID))
	if err != nil || string(b) != in {
		t.Fatalf("file: %q %v", b, err)
	}
	if fi, _ := os.Stat(d.file(dropID)); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if got := d.written(); len(got) != 1 {
		t.Errorf("files: %v", got) // no temp file left behind
	}
}

func TestPressDropTwiceKeepsTheFirst(t *testing.T) {
	d := newDrop(t)
	first := pressJSON(dropID, 0)
	d.run(dropID, first)
	out, err := d.run(dropID, pressJSON(dropID, 5))
	if err != nil || out != "" {
		t.Fatalf("second: %v %q", err, out)
	}
	if b, _ := os.ReadFile(d.file(dropID)); string(b) != first {
		t.Errorf("overwritten: %q", b)
	}
}

func TestPressDropSkipsAnIdThatAlreadyHasAResult(t *testing.T) {
	d := newDrop(t)
	res := filepath.Join(d.data, "state", "presses", "results")
	os.MkdirAll(res, 0o755)
	os.WriteFile(filepath.Join(res, dropID+".json"), []byte(`{"v":1}`), 0o644)
	if out, err := d.run(dropID, pressJSON(dropID, 0)); err != nil || out != "" {
		t.Fatalf("%v %q", err, out)
	}
	if _, err := os.Stat(d.file(dropID)); err == nil {
		t.Error("a second press file was written for an answered press")
	}
}

func TestPressDropRefusesBadInputAndWritesNothing(t *testing.T) {
	d := newDrop(t)
	other := "ffffffffffffffffffffffffffffffff"
	control := "11111111111111111111111111111111" // a good press first: only it may ever be on disk
	if out, err := d.run(control, pressJSON(control, 0)); err != nil {
		t.Fatalf("control: %v %q", err, out)
	}
	for name, tc := range map[string]struct{ id, in string }{
		"short id":         {"abc", pressJSON("abc", 0)},
		"upper-case id":    {strings.ToUpper(dropID), pressJSON(strings.ToUpper(dropID), 0)},
		"path in id":       {"../../../../tmp/" + dropID, pressJSON(dropID, 0)},
		"non-hex id":       {strings.Repeat("g", 32), pressJSON(strings.Repeat("g", 32), 0)},
		"id mismatch":      {dropID, pressJSON(other, 0)},
		"not json":         {dropID, "{nope SECRET-WORDS"},
		"json array":       {dropID, `["SECRET-WORDS"]`},
		"empty":            {dropID, ""},
		"over eight KB":    {dropID, pressJSON(dropID, 8300)},
		"one byte over 8K": {dropID, pressJSON(dropID, 8193-len(pressJSON(dropID, 0)))},
	} {
		out, err := d.run(tc.id, tc.in)
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 {
			t.Errorf("%s: %v, want exit 1", name, err)
		}
		if strings.Contains(out, "SECRET-WORDS") || strings.Contains(out, "a@example.com") {
			t.Errorf("%s: printed the input: %q", name, out)
		}
		if got := d.written(); len(got) != 1 || got[0] != d.file(control) {
			t.Errorf("%s: wrote %v", name, got)
		}
	}
}

func TestPressDropTakesExactlyEightKilobytes(t *testing.T) {
	d := newDrop(t)
	in := pressJSON(dropID, 0)
	in = pressJSON(dropID, 8192-len(in))
	if len(in) != 8192 {
		t.Fatalf("setup %d", len(in))
	}
	if out, err := d.run(dropID, in); err != nil {
		t.Fatalf("%v %q", err, out)
	}
	if _, err := os.Stat(d.file(dropID)); err != nil {
		t.Error(err)
	}
}

func TestPressDropNeedsAConfigAndAnId(t *testing.T) {
	d := newDrop(t)
	if out, err := d.run(dropID, pressJSON(dropID, 0)); err != nil { // it works when used properly
		t.Fatalf("%v %q", err, out)
	}
	os.Remove(d.file(dropID))
	for _, args := range [][]string{{"press-drop"}, {"press-drop", "-config", d.cfg}, {"press-drop", "-config", filepath.Join(d.data, "missing.yaml"), dropID}} {
		cmd := exec.Command(d.bin, args...)
		cmd.Stdin = strings.NewReader(pressJSON(dropID, 0))
		if err := cmd.Run(); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
	if got := d.written(); len(got) != 0 {
		t.Errorf("wrote %v", got)
	}
}

func TestPressDropCannotBeUsedToReadAnything(t *testing.T) { // R9: write-only
	d := newDrop(t)
	d.run(dropID, pressJSON(dropID, 0))
	out, _ := d.run(dropID, pressJSON(dropID, 0))
	if out != "" {
		t.Errorf("a repeat printed %q", out)
	}
}
