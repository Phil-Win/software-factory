package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Phil-Win/software-factory/internal/config"
	"github.com/Phil-Win/software-factory/internal/factory"
)

// runPressDrop writes one press file from stdin into <data_dir>/state/presses/in/<id>.json, for the
// engine to read (internal/factory/presses.go). It's the one command whatever delivers presses needs on
// this host: it only writes, prints nothing on success and never prints its input. A press already
// dropped, or already answered, is left alone (exit 0).
func runPressDrop(args []string) error {
	fs := flag.NewFlagSet("press-drop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfgPath := fs.String("config", "", "suite config, e.g. /etc/software-factory/<suite>.yaml")
	if err := fs.Parse(args); err != nil {
		return errors.New("usage: factory press-drop -config <file> <id>")
	}
	if *cfgPath == "" || fs.NArg() != 1 {
		return errors.New("usage: factory press-drop -config <file> <id>")
	}
	id := fs.Arg(0)
	if !factory.PressIDRE.MatchString(id) {
		return errors.New("press-drop: the id must be 32 lowercase hex characters")
	}
	if os.Geteuid() == 0 {
		return errors.New("press-drop: refusing to run as root: run as the suite's own user")
	}
	b, err := io.ReadAll(io.LimitReader(os.Stdin, pressDropMax+1))
	if err != nil {
		return errors.New("press-drop: couldn't read the press")
	}
	if len(b) > pressDropMax {
		return fmt.Errorf("press-drop: the press is larger than %d bytes", pressDropMax)
	}
	var p map[string]any
	if json.Unmarshal(b, &p) != nil || p == nil {
		return errors.New("press-drop: the press isn't a JSON object")
	}
	if got, _ := p["id"].(string); got != id {
		return errors.New("press-drop: the press's id isn't the one given")
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return errors.New("press-drop: the config can't be read")
	}
	in, results := factory.PressDirs(cfg.DataDir)
	name := id + ".json"
	for _, p := range []string{filepath.Join(in, name), filepath.Join(results, name)} {
		if _, err := os.Stat(p); err == nil {
			return nil // dropped or answered already
		}
	}
	if err := os.MkdirAll(in, 0o700); err != nil {
		return errors.New("press-drop: the intake folder can't be made")
	}
	tmp, err := os.CreateTemp(in, ".drop-*")
	if err != nil {
		return errors.New("press-drop: the press can't be written")
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return errors.New("press-drop: the press can't be written")
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return errors.New("press-drop: the press can't be written")
	}
	if err := tmp.Close(); err != nil {
		return errors.New("press-drop: the press can't be written")
	}
	// Link, not rename: a press that arrived meanwhile is never replaced.
	if err := os.Link(tmp.Name(), filepath.Join(in, name)); err != nil && !os.IsExist(err) {
		return errors.New("press-drop: the press can't be written")
	}
	return nil
}

const pressDropMax = 8192
